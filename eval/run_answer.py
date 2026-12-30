"""End-to-end /ask evaluation for citation fidelity, faithfulness, and abstention."""

from __future__ import annotations

import argparse
import json
import os
import sys
import time
import urllib.request
from collections import defaultdict
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path

from jsonschema import Draft202012Validator
from referencing import Registry, Resource

ROOT = Path(__file__).resolve().parents[1]
if str(ROOT) not in sys.path:
    sys.path.insert(0, str(ROOT))

from core.retrieval.config import PGVECTOR_CHANNELS  # noqa: E402
from core.retrieval.corpus import load_pages_jsonl  # noqa: E402
from core.text import page_lines  # noqa: E402
from eval.facts import check_facts  # noqa: E402
from eval.fingerprint import fingerprint  # noqa: E402
from eval.run_retrieval import _overlaps, load_cases  # noqa: E402
from scripts.local_stack import EVAL_PORT_OFFSET, local_ports, local_url, running_stack  # noqa: E402

DEFAULT_CASES = ROOT / "eval" / "datasets" / "enterprise_kb_v1.json"
DEFAULT_CORPUS = ROOT / "eval" / "fixtures" / "enterprise_pages.jsonl"
DEFAULT_MANIFEST = ROOT / "eval" / "fixtures" / "enterprise_documents.json"
SCHEMAS_DIR = ROOT / "contracts" / "schemas"
ABSTAIN_STATUSES = frozenset({"insufficient_evidence", "unverified"})
ANSWER_STATUSES = frozenset({"ok", "conflicting_evidence"})


def _schema_registry() -> tuple[Registry, dict[str, dict]]:
    registry = Registry()
    schemas: dict[str, dict] = {}
    for path in sorted(SCHEMAS_DIR.glob("*.schema.json")):
        schema = json.loads(path.read_text(encoding="utf-8"))
        resource = Resource.from_contents(schema)
        registry = registry.with_resource(schema["$id"], resource)
        registry = registry.with_resource(path.as_uri(), resource)
        schemas[path.name] = schema
    return registry, schemas


def _citation_matches_evidence(citation: dict, evidence: dict) -> bool:
    return (
        citation.get("document_id") == evidence["document_id"]
        and int(citation.get("page", 0)) == int(evidence["page"])
        and _overlaps(
            int(citation.get("line_start", 0)),
            int(citation.get("line_end", 0)),
            int(evidence["line_start"]),
            int(evidence["line_end"]),
        )
    )


def verified_citations(citations: list[dict], hard_negatives: list[dict], pages: dict | None) -> list[dict]:
    """Shared authenticity gate for the frozen and evidence-equivalence scorers."""
    def valid(item: dict) -> bool:
        if any(_citation_matches_evidence(item, hn) for hn in hard_negatives):
            return False
        if not item.get("quote", "").strip():
            return False
        if pages is None:
            return True
        source = pages.get((item["document_id"], item["page"]), [])
        start, end = item["line_start"], item["line_end"]
        return 1 <= start <= end <= len(source) and page_lines(item["quote"]) == source[start - 1:end]

    return [c for c in citations if valid(c)]


def score_answer(case: dict, payload: dict, latency_ms: float, *, pages: dict | None = None) -> dict:
    """Compute EvalResult payload and auxiliary classification flags for one case."""

    is_negative = case["type"] == "negative"
    status = str(payload.get("status", ""))
    citations = list(payload.get("citations") or [])
    answer_text = str(payload.get("answer", ""))
    abstained = status in ABSTAIN_STATUSES and len(citations) == 0
    answered = status in ANSWER_STATUSES and len(citations) > 0

    checks = []
    if is_negative:
        citation_precision = 1.0 if len(citations) == 0 else 0.0
        citation_recall = 1.0 if len(citations) == 0 else 0.0
        faithfulness = 1.0 if abstained else 0.0
        abstention = 1.0 if abstained else 0.0
        passed = abstained
    else:
        gold = list(case.get("gold_evidence") or [])
        acceptable = gold + list(case.get("acceptable_evidence") or [])
        hard_negatives = list(case.get("hard_negatives") or [])

        verified = verified_citations(citations, hard_negatives, pages)
        good = sum(any(_citation_matches_evidence(c, ev) for ev in acceptable) for c in verified)
        citation_precision = good / len(citations) if citations else 0.0
        covered = sum(any(_citation_matches_evidence(c, ev) for c in verified) for ev in gold)
        citation_recall = covered / len(gold) if gold else 0.0
        checks = check_facts(case, answer_text, verified, pages)
        correct = sum(f["answer_match"] and f["evidence_match"] for f in checks)
        faithful = (
            answered and status == "ok" and bool(checks) and correct == len(checks)
            and len(verified) == len(citations) and citation_recall == 1
        )
        faithfulness = float(faithful)
        abstention = float(answered)
        passed = faithful

    result = {
        "case_id": case["case_id"],
        "status": "pass" if passed else "fail",
        "metrics": {
            "citation_precision": citation_precision,
            "citation_recall": citation_recall,
            "faithfulness": faithfulness,
            "abstention": abstention,
        },
        "latency_ms": round(latency_ms, 2),
        "answer": payload,
    }
    if not is_negative:
        result["facts"] = checks
        result["metrics"]["fact_accuracy"] = correct / len(checks) if checks else 0.0
        if not checks:
            result["error"] = "no expected facts annotated"
    return result


def summarize_results(cases: list[dict], results: list[dict]) -> dict[str, object]:
    total = len(results)
    if total == 0:
        return {}

    latencies = sorted(item["latency_ms"] for item in results)
    p50 = latencies[total // 2]
    p95 = latencies[min(total - 1, int(total * 0.95))]

    pos_results = [r for c, r in zip(cases, results, strict=True) if c["type"] != "negative"]
    neg_results = [r for c, r in zip(cases, results, strict=True) if c["type"] == "negative"]

    # Abstention confusion matrix over negative=positive class for abstention:
    tp_abstain = sum(1 for r in neg_results if r["metrics"]["abstention"] == 1.0)
    fn_abstain = len(neg_results) - tp_abstain
    fp_abstain = sum(1 for r in pos_results if r["metrics"]["abstention"] == 0.0)

    abstention_precision = (
        tp_abstain / (tp_abstain + fp_abstain) if (tp_abstain + fp_abstain) > 0 else 1.0
    )
    abstention_recall = tp_abstain / len(neg_results) if neg_results else 1.0
    false_answer_rate = fn_abstain / len(neg_results) if neg_results else 0.0

    groups: dict[str, list[dict]] = defaultdict(list)
    for case, res in zip(cases, results, strict=True):
        groups[f"type:{case['type']}"].append(res)
        groups[f"split:{case['split']}"].append(res)

    # Count expected facts even when the service or validator failed entirely.
    facts_total = 0
    for case in cases:
        if case["type"] != "negative":
            expected = case.get("expected") or {}
            facts_total += len(expected.get("facts", [])) or int("value" in expected)
    supported = sum(
        f["answer_match"] and f["evidence_match"]
        for item in results for f in item.get("facts", [])
    )
    return {
        "facts_total": facts_total,
        "facts_correct": supported,
        "fact_accuracy": supported / facts_total if facts_total else 0.0,
        "total": total,
        "passed": sum(1 for r in results if r["status"] == "pass"),
        "pass_rate": sum(1 for r in results if r["status"] == "pass") / total,
        "citation_precision": sum(r["metrics"]["citation_precision"] for r in results) / total,
        "citation_recall": sum(r["metrics"]["citation_recall"] for r in results) / total,
        "faithfulness": sum(r["metrics"]["faithfulness"] for r in results) / total,
        "abstention_accuracy": sum(r["metrics"]["abstention"] for r in results) / total,
        "abstention_precision": abstention_precision,
        "abstention_recall": abstention_recall,
        "false_answer_rate": false_answer_rate,
        "p50_latency_ms": p50,
        "p95_latency_ms": p95,
        "groups": {
            key: {
                "n": len(items),
                "pass_rate": sum(1 for item in items if item["status"] == "pass") / len(items),
                "citation_precision": sum(i["metrics"]["citation_precision"] for i in items) / len(items),
                "citation_recall": sum(i["metrics"]["citation_recall"] for i in items) / len(items),
                "faithfulness": sum(i["metrics"]["faithfulness"] for i in items) / len(items),
            }
            for key, items in sorted(groups.items())
        },
    }


class ModelUnavailable(RuntimeError):
    """A degraded response must not be published as a live model benchmark."""


def _call_ask(ask_url: str, case: dict, timeout: float = 90.0) -> tuple[dict, float, str]:
    body = {"question": case["question"], "top_k": 4}
    if case.get("filters"):
        body["filters"] = case["filters"]
    req = urllib.request.Request(
        ask_url,
        data=json.dumps(body, ensure_ascii=False).encode("utf-8"),
        headers={"Content-Type": "application/json"},
        method="POST",
    )
    started = time.perf_counter()
    with urllib.request.urlopen(req, timeout=timeout) as resp:
        model_status = resp.headers.get("X-Model-Status", "unknown")
        payload = json.loads(resp.read().decode("utf-8"))
    elapsed_ms = (time.perf_counter() - started) * 1000.0
    return payload, elapsed_ms, model_status


def _run_with_spawned_stack(
    cases: list[dict],
    *,
    corpus: Path,
    manifest: Path,
    llm: bool,
    retrieval_channel: str | None = None,
    answer_validator: Draft202012Validator,
    result_validator: Draft202012Validator,
) -> tuple[list[dict], dict]:
    ports = local_ports(EVAL_PORT_OFFSET)
    env = dict(
        os.environ,
        RETRIEVAL_CORPUS=str(corpus),
        RETRIEVAL_MANIFEST=str(manifest),
        LLM_ENABLED="true" if llm else "false",
    )
    if retrieval_channel:
        env["RETRIEVAL_CHANNEL"] = retrieval_channel
    expected_channel = env.get("RETRIEVAL_CHANNEL")
    # Offline evaluations must not publish to an unrelated live database.
    if expected_channel not in PGVECTOR_CHANNELS:
        env.pop("DATABASE_URL", None)
    if expected_channel in PGVECTOR_CHANNELS:
        from workers.retrieval.pg_store import load_from_postgres

        dsn = env.get("DATABASE_URL")
        if not dsn:
            raise ValueError("pgvector evaluation requires DATABASE_URL")
        pages, _ = load_from_postgres(dsn)
        if {(page.document_id, page.page): page.text for page in pages} != {
            (page.document_id, page.page): page.text for page in load_pages_jsonl(corpus)
        }:
            raise ValueError("PostgreSQL pages do not match the answer evaluation corpus")
    with running_stack(ports, env, log_prefix="eval-") as retrieval:
        if expected_channel in PGVECTOR_CHANNELS and retrieval.get("channel") != expected_channel:
            raise RuntimeError("spawned retrieval is not running the requested pgvector channel")
        return _evaluate_cases(
            local_url(ports["gateway"]) + "/ask",
            cases,
            corpus=corpus,
            answer_validator=answer_validator,
            result_validator=result_validator,
        ), retrieval


def _evaluate_cases(
    ask_url: str,
    cases: list[dict],
    *,
    corpus: Path,
    answer_validator: Draft202012Validator,
    result_validator: Draft202012Validator,
    workers: int = 1,
    require_model: bool = False,
) -> list[dict]:
    pages = {(p.document_id, p.page): page_lines(p.text) for p in load_pages_jsonl(corpus)}

    def evaluate(case: dict) -> dict:
        try:
            payload, latency_ms, model_status = _call_ask(ask_url, case)
            if require_model and model_status != "available":
                raise ModelUnavailable(f"{case['case_id']}: model status {model_status}, aborting live evaluation")
            answer_validator.validate(payload)
            result = score_answer(case, payload, latency_ms, pages=pages)
        except ModelUnavailable:
            raise
        except Exception as exc:
            result = {
                "case_id": case["case_id"],
                "status": "error",
                "metrics": {
                    "citation_precision": 0.0,
                    "citation_recall": 0.0,
                    "faithfulness": 0.0,
                    "abstention": 0.0,
                },
                "latency_ms": 0.0,
                "error": str(exc),
            }
        result_validator.validate(result)
        return result

    if workers == 1:
        return [evaluate(case) for case in cases]
    with ThreadPoolExecutor(max_workers=workers) as executor:
        # Bound in-flight work so a provider outage stops queued requests.
        results = []
        for i in range(0, len(cases), workers):
            results.extend(executor.map(evaluate, cases[i:i + workers]))
            print(f"Evaluated {len(results)}/{len(cases)}", file=sys.stderr, flush=True)
        return results


def build_markdown(
    cases: list[dict],
    results: list[dict],
    summary: dict[str, object],
    *,
    corpus: Path,
    cases_path: Path,
    mode: str,
    retrieval: dict | None = None,
) -> str:
    fp = fingerprint(corpus, cases_path)
    lines = [
        "# End-to-end /ask evaluation",
        "",
        f"- mode: `{mode}`",
        *(
            [f"- retrieval: `{retrieval['channel']}`, `{retrieval['embedding_model']}` "
             f"({retrieval['embedding_dim']} dimensions), {retrieval['chunks']} indexed chunks"]
            if retrieval and "embedding_model" in retrieval else []
        ),
        f"- cases: `{cases_path.name}` ({summary['total']})",
        f"- corpus: `{corpus}`",
        f"- corpus_sha256: `{fp['corpus_sha256']}`",
        f"- config_sha256: `{fp['config_sha256']}`",
        f"- cases_sha256: `{fp['cases_sha256']}`",
        f"- git_rev: `{fp['git_rev']}`",
        f"- **pass rate: {summary['passed']}/{summary['total']} ({summary['pass_rate']:.3f})**",
        f"- verified facts: {summary['facts_correct']}/{summary['facts_total']} ({summary['fact_accuracy']:.3f})",
        f"- citation_precision: {summary['citation_precision']:.3f}",
        f"- citation_recall: {summary['citation_recall']:.3f}",
        f"- faithfulness: {summary['faithfulness']:.3f}",
        f"- abstention_accuracy: {summary['abstention_accuracy']:.3f}",
        f"- abstention_precision / recall: {summary['abstention_precision']:.3f} / {summary['abstention_recall']:.3f}",
        f"- false_answer_rate: {summary['false_answer_rate']:.3f}",
        f"- latency p50 / p95 (ms): {summary['p50_latency_ms']:.1f} / {summary['p95_latency_ms']:.1f}",
        "",
        "| case | type | result | ask status | cit prec | cit rec | faithful | abstain | ms |",
        "|---|---|---|---|---:|---:|---:|---:|---:|",
    ]
    for case, res in zip(cases, results, strict=True):
        m = res["metrics"]
        ans_status = (res.get("answer") or {}).get("status", "error")
        lines.append(
            f"| {case['case_id']} | {case['type']} | {res['status']} | {ans_status} | "
            f"{m['citation_precision']:.2f} | {m['citation_recall']:.2f} | "
            f"{m['faithfulness']:.2f} | {m['abstention']:.2f} | {res['latency_ms']:.1f} |"
        )
    if summary["passed"] != summary["total"]:
        lines.extend(["", "## Failed checks", ""])
    for res in results:
        if res["status"] == "pass":
            continue
        failures = [
            f"{fact['name']} ({field})" for fact in res.get("facts", [])
            for field in ("answer_match", "evidence_match") if not fact[field]
        ]
        lines.append(f"- {res['case_id']} — " + (", ".join(failures) or res.get("error") or "status or citations"))
    return "\n".join(lines)


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--cases", type=Path, default=DEFAULT_CASES)
    parser.add_argument("--corpus", type=Path, default=DEFAULT_CORPUS)
    parser.add_argument("--manifest", type=Path, default=DEFAULT_MANIFEST)
    parser.add_argument("--ask-url", default=None, help="Existing /ask endpoint; omit to spawn local stack")
    parser.add_argument("--require-model", action="store_true",
                        help="Abort if the live Agent does not confirm model availability")
    parser.add_argument("--workers", type=int, default=1, help="Concurrent requests to an existing --ask-url (1-8)")
    parser.add_argument("--llm", action="store_true", help="Enable LLM_ENABLED=true when spawning local stack")
    parser.add_argument("--retrieval-channel", help="Retrieval channel for the spawned stack")
    parser.add_argument("--out", type=Path, default=ROOT / "eval-results" / "answer_enterprise_v1.md")
    parser.add_argument("--json-out", type=Path, default=ROOT / "eval-results" / "answer_enterprise_v1.json")
    args = parser.parse_args(argv)

    if not 1 <= args.workers <= 8 or (args.workers > 1 and not args.ask_url):
        parser.error("--workers requires a live URL for concurrency, range 1-8")
    if args.require_model and not args.ask_url:
        parser.error("--require-model needs --ask-url")
    cases = load_cases(args.cases)
    registry, schemas = _schema_registry()
    answer_validator = Draft202012Validator(schemas["answer.schema.json"], registry=registry)
    result_validator = Draft202012Validator(schemas["eval-result.schema.json"], registry=registry)

    retrieval = None
    if args.ask_url:
        if args.retrieval_channel:
            parser.error("--retrieval-channel applies only to a spawned stack")
        try:
            results = _evaluate_cases(
                args.ask_url,
                cases,
                corpus=args.corpus,
                workers=args.workers,
                require_model=args.require_model,
                answer_validator=answer_validator,
                result_validator=result_validator,
            )
        except ModelUnavailable as exc:
            parser.exit(2, f"{exc}\n")
        mode = f"live:{args.ask_url}"
    else:
        results, retrieval = _run_with_spawned_stack(
            cases,
            corpus=args.corpus,
            manifest=args.manifest,
            llm=args.llm,
            retrieval_channel=args.retrieval_channel,
            answer_validator=answer_validator,
            result_validator=result_validator,
        )
        mode = "llm" if args.llm else "extractive"

    summary = summarize_results(cases, results)
    markdown = build_markdown(
        cases,
        results,
        summary,
        corpus=args.corpus,
        cases_path=args.cases,
        mode=mode,
        retrieval=retrieval,
    )
    args.out.parent.mkdir(parents=True, exist_ok=True)
    args.out.write_text(markdown, encoding="utf-8")
    args.json_out.parent.mkdir(parents=True, exist_ok=True)
    args.json_out.write_text(
        json.dumps(
            {"mode": mode, "workers": args.workers, "retrieval": retrieval,
             "fingerprint": fingerprint(args.corpus, args.cases), "summary": summary, "results": results},
            ensure_ascii=False, indent=2,
        ) + "\n",
        encoding="utf-8",
    )
    print(markdown)
    return 0


if __name__ == "__main__":
    raise SystemExit(main())

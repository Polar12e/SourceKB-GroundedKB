"""End-to-end /ask evaluation for citation fidelity, faithfulness, and abstention."""

from __future__ import annotations

import argparse
import json
import os
import re
import subprocess
import sys
import time
import urllib.error
import urllib.request
from collections import defaultdict
from pathlib import Path

from jsonschema import Draft202012Validator
from referencing import Registry, Resource

ROOT = Path(__file__).resolve().parents[1]
if str(ROOT) not in sys.path:
    sys.path.insert(0, str(ROOT))

from eval.fingerprint import fingerprint  # noqa: E402
from eval.run_retrieval import _overlaps, load_cases  # noqa: E402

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


def _normalize_text(value: str) -> str:
    return re.sub(r"[\s,，]+", "", value).lower()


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


def score_answer(case: dict, payload: dict, latency_ms: float) -> dict:
    """Compute EvalResult payload and auxiliary classification flags for one case."""

    is_negative = case["type"] == "negative"
    status = str(payload.get("status", ""))
    citations = list(payload.get("citations") or [])
    answer_text = str(payload.get("answer", ""))
    abstained = status in ABSTAIN_STATUSES and len(citations) == 0
    answered = status in ANSWER_STATUSES and len(citations) > 0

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

        if citations:
            good = sum(
                1
                for item in citations
                if any(_citation_matches_evidence(item, ev) for ev in acceptable)
                and not any(_citation_matches_evidence(item, hn) for hn in hard_negatives)
            )
            citation_precision = good / len(citations)
        else:
            citation_precision = 0.0

        if gold:
            covered = sum(
                1
                for ev in gold
                if any(_citation_matches_evidence(item, ev) for item in citations)
            )
            citation_recall = covered / len(gold)
        else:
            citation_recall = 1.0

        expected = (case.get("expected") or {}).get("value")
        value_ok = True
        if expected:
            value_ok = _normalize_text(str(expected)) in _normalize_text(answer_text)

        faithfulness = 1.0 if (answered and citation_precision > 0 and value_ok) else 0.0
        abstention = 1.0 if answered else 0.0
        passed = answered and citation_recall > 0 and faithfulness == 1.0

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

    return {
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


def _call_ask(ask_url: str, case: dict, timeout: float = 30.0) -> tuple[dict, float]:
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
        payload = json.loads(resp.read().decode("utf-8"))
    elapsed_ms = (time.perf_counter() - started) * 1000.0
    return payload, elapsed_ms


def _wait_health(port: int, timeout: float = 15.0) -> None:
    deadline = time.time() + timeout
    while time.time() < deadline:
        try:
            with urllib.request.urlopen(f"http://127.0.0.1:{port}/healthz", timeout=1) as resp:
                if resp.status == 200:
                    return
        except Exception:
            time.sleep(0.1)
    raise RuntimeError(f"service on port {port} did not become healthy")


def _ensure_go_binaries() -> None:
    required = [ROOT / "bin" / name for name in ("gateway", "agent", "model-gateway")]
    if all(path.exists() for path in required):
        return
    subprocess.run(["make", "-s", "build"], cwd=ROOT, check=True)


def _run_with_spawned_stack(
    cases: list[dict],
    *,
    corpus: Path,
    manifest: Path,
    llm: bool,
    answer_validator: Draft202012Validator,
    result_validator: Draft202012Validator,
) -> list[dict]:
    _ensure_go_binaries()
    env = os.environ.copy()
    env.update(
        {
            "RETRIEVAL_CORPUS": str(corpus),
            "RETRIEVAL_MANIFEST": str(manifest),
            "GATEWAY_PORT": "19080",
            "RETRIEVAL_PORT": "19081",
            "AGENT_PORT": "19083",
            "MODEL_GATEWAY_PORT": "19084",
            "RETRIEVAL_URL": "http://127.0.0.1:19081",
            "AGENT_URL": "http://127.0.0.1:19083",
            "MODEL_GATEWAY_URL": "http://127.0.0.1:19084",
            "LLM_ENABLED": "true" if llm else "false",
        }
    )
    procs = [
        subprocess.Popen(
            [sys.executable, "-m", "uvicorn", "workers.retrieval.app:app", "--host", "127.0.0.1", "--port", "19081"],
            cwd=ROOT,
            env=env,
            stdout=subprocess.DEVNULL,
            stderr=subprocess.DEVNULL,
        ),
        subprocess.Popen([str(ROOT / "bin" / "model-gateway")], cwd=ROOT, env=env, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL),
        subprocess.Popen([str(ROOT / "bin" / "agent")], cwd=ROOT, env=env, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL),
        subprocess.Popen([str(ROOT / "bin" / "gateway")], cwd=ROOT, env=env, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL),
    ]
    try:
        for port in (19081, 19084, 19083, 19080):
            _wait_health(port)
        return _evaluate_cases(
            "http://127.0.0.1:19080/ask",
            cases,
            answer_validator=answer_validator,
            result_validator=result_validator,
        )
    finally:
        for proc in procs:
            proc.terminate()
        for proc in procs:
            proc.wait(timeout=5)


def _evaluate_cases(
    ask_url: str,
    cases: list[dict],
    *,
    answer_validator: Draft202012Validator,
    result_validator: Draft202012Validator,
) -> list[dict]:
    results: list[dict] = []
    for case in cases:
        try:
            payload, latency_ms = _call_ask(ask_url, case)
            answer_validator.validate(payload)
            result = score_answer(case, payload, latency_ms)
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
        results.append(result)
    return results


def build_markdown(
    cases: list[dict],
    results: list[dict],
    summary: dict[str, object],
    *,
    corpus: Path,
    cases_path: Path,
    mode: str,
) -> str:
    fp = fingerprint(corpus, cases_path)
    lines = [
        "# End-to-end /ask evaluation",
        "",
        f"- mode: `{mode}`",
        f"- cases: `{cases_path.name}` ({summary['total']})",
        f"- corpus: `{corpus}`",
        f"- corpus_sha256: `{fp['corpus_sha256']}`",
        f"- config_sha256: `{fp['config_sha256']}`",
        f"- cases_sha256: `{fp['cases_sha256']}`",
        f"- git_rev: `{fp['git_rev']}`",
        f"- **pass rate: {summary['passed']}/{summary['total']} ({summary['pass_rate']:.3f})**",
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
    lines.append("")
    return "\n".join(lines)


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--cases", type=Path, default=DEFAULT_CASES)
    parser.add_argument("--corpus", type=Path, default=DEFAULT_CORPUS)
    parser.add_argument("--manifest", type=Path, default=DEFAULT_MANIFEST)
    parser.add_argument("--ask-url", default=None, help="Existing /ask endpoint; omit to spawn local stack")
    parser.add_argument("--llm", action="store_true", help="Enable LLM_ENABLED=true when spawning local stack")
    parser.add_argument("--out", type=Path, default=ROOT / "eval-results" / "answer_enterprise_v1.md")
    parser.add_argument("--json-out", type=Path, default=ROOT / "eval-results" / "answer_enterprise_v1.json")
    args = parser.parse_args(argv)

    cases = load_cases(args.cases)
    registry, schemas = _schema_registry()
    answer_validator = Draft202012Validator(schemas["answer.schema.json"], registry=registry)
    result_validator = Draft202012Validator(schemas["eval-result.schema.json"], registry=registry)

    if args.ask_url:
        results = _evaluate_cases(
            args.ask_url,
            cases,
            answer_validator=answer_validator,
            result_validator=result_validator,
        )
        mode = f"live:{args.ask_url}"
    else:
        results = _run_with_spawned_stack(
            cases,
            corpus=args.corpus,
            manifest=args.manifest,
            llm=args.llm,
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
    )
    args.out.parent.mkdir(parents=True, exist_ok=True)
    args.out.write_text(markdown, encoding="utf-8")
    args.json_out.parent.mkdir(parents=True, exist_ok=True)
    args.json_out.write_text(
        json.dumps({"mode": mode, "summary": summary, "results": results}, ensure_ascii=False, indent=2) + "\n",
        encoding="utf-8",
    )
    print(markdown)
    return 0


if __name__ == "__main__":
    raise SystemExit(main())

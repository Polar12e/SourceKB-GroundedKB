"""Cross-document A/B with per-company, split and filter-correctness results."""

from __future__ import annotations

import argparse
import json
import os
import sys
import time
from collections import defaultdict
from dataclasses import asdict
from math import ceil
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
if str(ROOT) not in sys.path:
    sys.path.insert(0, str(ROOT))

from core.retrieval.config import PGVECTOR_CHANNELS, load_config  # noqa: E402
from core.retrieval.corpus import load_pages_jsonl  # noqa: E402
from core.retrieval.documents import load_documents_manifest  # noqa: E402
from eval.fingerprint import fingerprint  # noqa: E402
from eval.run_retrieval import evaluate_case, load_cases  # noqa: E402
from workers.retrieval.filters import matches_filters  # noqa: E402
from workers.retrieval.pipeline import build_channel  # noqa: E402

CHANNELS = ("bm25", "expanded", "dense", "hybrid")


def summarize(metrics: list) -> dict:
    total = len(metrics)
    return {
        "n": total,
        "hit_at_k": sum(item.hit_at_k for item in metrics) / total,
        "recall_at_k": sum(item.recall_at_k for item in metrics) / total,
        "mrr": sum(item.mrr for item in metrics) / total,
        "precision_at_k": sum(item.precision_at_k for item in metrics) / total,
        "chunk_hit_at_k": sum(item.chunk_hit_at_k for item in metrics) / total,
        "chunk_recall_at_k": sum(item.chunk_recall_at_k for item in metrics) / total,
        "ndcg_at_10": sum(item.ndcg_at_10 for item in metrics) / total,
        "hard_negative_hits": sum(item.hard_negative_hits for item in metrics),
    }


def run_channel(name, pages, documents, config, cases, top_k, *, dsn=""):
    started = time.perf_counter()
    backend = {}
    if name in PGVECTOR_CHANNELS:
        from workers.retrieval.pg_vector import PgVectorSearch

        index = PgVectorSearch(name, dsn, config)
        if index.pages != {(page.document_id, page.page): page.text for page in pages}:
            raise ValueError("PostgreSQL pages do not match the cross-document corpus")
        backend = index.retrieval_status()
    else:
        index = build_channel(name, pages, documents, config)
    build_seconds = time.perf_counter() - started
    if backend:
        # Use a filtered real query so the plan also verifies filtered ANN.
        probe = next(case for case in cases if case.get("filters"))
        ids = [
            doc_id for doc_id in index.documents
            if matches_filters(doc_id, index.documents, probe["filters"])
        ]
        backend["explain_analyze"] = index.dense.nearest(probe["question"], ids, 10, explain=True)[0][0][0]
        if backend["hnsw_index"] not in json.dumps(backend["explain_analyze"]):
            raise RuntimeError("PostgreSQL plan did not use the configured HNSW index")
    groups: dict[str, list] = defaultdict(list)
    filter_ok = True
    per_case = []
    for case in cases:
        filters = case.get("filters") or {}
        started = time.perf_counter()
        hits = index.search(case["question"], top_k=max(top_k, 10), filters=filters)
        latency_ms = (time.perf_counter() - started) * 1000
        if any(not matches_filters(hit.document_id, documents, filters) for hit in hits):
            filter_ok = False
        if case.get("type") == "negative":
            per_case.append({
                "case_id": case["case_id"], "negative": True, "latency_ms": round(latency_ms, 2),
                "hit_channels": [hit.channels for hit in hits[:top_k]],
            })
            continue
        metric = evaluate_case(hits, case, top_k)
        groups[f"company:{filters.get('company', 'all')}"].append(metric)
        groups[f"split:{case['split']}"].append(metric)
        per_case.append({
            "case_id": case["case_id"], "latency_ms": round(latency_ms, 2),
            "hit_channels": [hit.channels for hit in hits[:top_k]], **asdict(metric),
        })
    latencies = sorted(item["latency_ms"] for item in per_case)
    return {
        "channel": name,
        "build_seconds": build_seconds,
        "filter_ok": filter_ok,
        "overall": None,
        "groups": {key: summarize(values) for key, values in groups.items()},
        "p50_ms": latencies[ceil(len(latencies) * 0.5) - 1],
        "p95_ms": latencies[ceil(len(latencies) * 0.95) - 1],
        "cases": per_case,
        "backend": backend,
    }


def channel_overall(rows: list) -> dict:
    # Each case is counted once in "overall"; compute from company groups with
    # weighted n (company groups partition the cases).
    company_groups = [value for key, value in rows["groups"].items() if key.startswith("company:")]
    total = sum(group["n"] for group in company_groups)
    return {
        "n": total,
        "hit_at_k": sum(group["hit_at_k"] * group["n"] for group in company_groups) / total,
        "recall_at_k": sum(group["recall_at_k"] * group["n"] for group in company_groups) / total,
        "mrr": sum(group["mrr"] * group["n"] for group in company_groups) / total,
        "precision_at_k": sum(group["precision_at_k"] * group["n"] for group in company_groups) / total,
        "chunk_hit_at_k": sum(group["chunk_hit_at_k"] * group["n"] for group in company_groups) / total,
        "chunk_recall_at_k": sum(group["chunk_recall_at_k"] * group["n"] for group in company_groups) / total,
        "ndcg_at_10": sum(group["ndcg_at_10"] * group["n"] for group in company_groups) / total,
        "hard_negative_hits": sum(group["hard_negative_hits"] for group in company_groups),
    }


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--cases", type=Path, default=ROOT / "eval" / "datasets" / "finance_crossdoc_v1.json")
    parser.add_argument("--corpus", type=Path, default=ROOT / "data" / "private" / "corpus" / "pages.jsonl")
    parser.add_argument("--manifest", type=Path, default=ROOT / "data" / "manifests" / "documents.json")
    parser.add_argument("--top-k", type=int, default=4)
    parser.add_argument("--channels", default=",".join(CHANNELS))
    parser.add_argument("--dsn", default=os.getenv("DATABASE_URL", ""))
    parser.add_argument("--out", type=Path, default=ROOT / "eval-results" / "crossdoc_ab.md")
    parser.add_argument("--json-out", type=Path)
    args = parser.parse_args(argv)

    cases = load_cases(args.cases)
    pages = load_pages_jsonl(args.corpus)
    documents = load_documents_manifest(args.manifest)
    config = load_config()
    requested = [name.strip() for name in args.channels.split(",") if name.strip()]
    if set(requested).intersection(PGVECTOR_CHANNELS) and not args.dsn:
        parser.error("PostgreSQL channels require DATABASE_URL or --dsn")
    rows = [
        run_channel(name, pages, documents, config, cases, args.top_k, dsn=args.dsn)
        for name in requested
    ]
    for row in rows:
        row["overall"] = channel_overall(row)

    retrieval_cases = [case for case in cases if case.get("type") != "negative"]
    negative_count = len(cases) - len(retrieval_cases)
    companies = sorted({(case.get("filters") or {}).get("company", "all") for case in retrieval_cases})
    splits = sorted({case["split"] for case in retrieval_cases})
    fp = fingerprint(args.corpus, args.cases)
    case_desc = (
        f"{len(cases)} ({len(retrieval_cases)} retrieval + {negative_count} negative)"
        if negative_count else f"{len(cases)}"
    )
    lines = [
        "# Cross-document retrieval A/B",
        "",
        f"- cases: `{args.cases.name}` ({case_desc})",
        f"- corpus: `{args.corpus}`",
        f"- pages: {len(pages)}",
        f"- top_k: {args.top_k}",
        f"- corpus_sha256: `{fp['corpus_sha256']}`",
        f"- config_sha256: `{fp['config_sha256']}`",
        f"- cases_sha256: `{fp['cases_sha256']}`",
        f"- git_rev: `{fp['git_rev']}`",
        "",
        "## Overall",
        "",
        f"| channel | build s | search p50/p95 ms | page Hit@{args.top_k} | chunk Hit@{args.top_k} | page Recall@{args.top_k} | chunk Recall@{args.top_k} | page MRR | chunk nDCG@10 | hard_neg | filters |",
        "|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---|",
    ]
    for row in rows:
        item = row["overall"]
        lines.append(
            f"| {row['channel']} | {row['build_seconds']:.2f} | {row['p50_ms']:.1f}/{row['p95_ms']:.1f} | {item['hit_at_k']:.3f} | "
            f"{item['chunk_hit_at_k']:.3f} | {item['recall_at_k']:.3f} | {item['chunk_recall_at_k']:.3f} | "
            f"{item['mrr']:.3f} | {item['ndcg_at_10']:.3f} | {item['hard_negative_hits']} | "
            f"{'OK' if row['filter_ok'] else 'FAIL'} |"
        )

    for title, prefix, keys in (
        ("By company", "company:", companies),
        ("By split", "split:", splits),
    ):
        lines += ["", f"## {title}", "", "| channel | " + " | ".join(keys) + " |", "|---|" + "---:|" * len(keys)]
        for row in rows:
            cells = []
            for key in keys:
                value = row["groups"].get(prefix + key)
                cells.append(f"{value['hit_at_k']:.3f}" if value else "-")
            lines.append(f"| {row['channel']} | " + " | ".join(cells) + " |")

    lines.append("")
    backend = next((row["backend"] for row in rows if row["backend"]), None)
    if backend:
        lines += [
            "## PostgreSQL execution",
            "",
            f"- Embedding API model: `{backend['embedding_model']}` ({backend['embedding_dim']} dimensions)",
            f"- Model revision: `{backend['embedding_revision']}`",
            f"- PostgreSQL chunks: {backend['chunks']}",
            f"- Filtered EXPLAIN ANALYZE used HNSW index `{backend['hnsw_index']}`.",
            "",
        ]
    args.out.parent.mkdir(parents=True, exist_ok=True)
    args.out.write_text("\n".join(lines), encoding="utf-8")
    print("\n".join(lines))
    payload = json.dumps({"fingerprint": fp, "top_k": args.top_k, "rows": rows}, ensure_ascii=False, indent=2)
    if args.json_out:
        args.json_out.parent.mkdir(parents=True, exist_ok=True)
        args.json_out.write_text(payload + "\n", encoding="utf-8")
    else:
        print(json.dumps({"rows": [
            {key: value for key, value in row.items() if key != "cases"} for row in rows
        ]}, ensure_ascii=False, indent=2))
    return 0


if __name__ == "__main__":
    raise SystemExit(main())

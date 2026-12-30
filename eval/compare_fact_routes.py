"""Compare matched live samples with the frozen financial scorers and optional Agent JSON logs."""
import argparse
import json
import re
import statistics
import sys
from collections import Counter
from pathlib import Path

from core.retrieval.corpus import load_pages_jsonl
from core.retrieval.documents import load_documents_manifest
from core.text import page_lines
from eval.compare_answers import markdown, replay, summarize
from eval.equivalence import load_proofs
from eval.facts import normalize
from eval.fingerprint import sha256_file
from eval.run_retrieval import load_cases


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--subset", type=Path, required=True)
    parser.add_argument("--out", type=Path, required=True)
    parser.add_argument("--stdin-traces", action="store_true")
    parser.add_argument("runs", nargs="+", type=Path)
    args = parser.parse_args()
    dataset = Path("eval/datasets/finance_crossdoc_v1.json")
    corpus = Path("data/private/corpus/pages.jsonl")
    manifest = Path("data/manifests/documents.json")
    proof_path = Path("eval/proofs/finance_crossdoc_v1.json")
    cases = load_cases(dataset)
    subset = load_cases(args.subset)
    if not all(c in cases for c in subset):
        parser.error("subset annotations differ from the frozen finance dataset")
    pages = {(p.document_id, p.page): page_lines(p.text) for p in load_pages_jsonl(corpus)}
    docs = load_documents_manifest(manifest)
    issuers = {key: normalize(re.split(r"(?:19|20)\d{2}", d.title)[0]) for key, d in docs.items()}
    proofs = load_proofs(proof_path, dataset, corpus, cases, pages, {k: d.company for k, d in docs.items()})
    traces = {}
    if args.stdin_traces:
        for line in sys.stdin:
            if not line.startswith("{"):
                continue
            event = json.loads(line)
            if event.get("msg") in ("ask trace", "fact execution"):
                traces.setdefault(event["trace_id"], {}).update(
                    {k: event[k] for k in ("outcome", "operation", "decision") if k in event})
    reports, stats = [], []
    for path in args.runs:
        data = json.loads(path.read_text())
        fp = data["fingerprint"]
        if fp["corpus_sha256"] != sha256_file(corpus):
            parser.error("different corpus")
        selected = {c["case_id"] for c in subset}
        if fp["cases_sha256"] == sha256_file(dataset):
            data["results"] = [r for r in data["results"] if r["case_id"] in selected]
        elif fp["cases_sha256"] != sha256_file(args.subset):
            parser.error("unrecognized run dataset")
        rows = replay(data, subset, pages, proofs, issuers)
        for row in rows:
            row.update(traces.get(row["trace_id"], {}))
        reports.append(dict(file=str(path), sha256=sha256_file(path), results=rows, summary=summarize(rows)))
        latencies = [r["latency_ms"] for r in data["results"] if r["status"] != "error"]
        routes = Counter(r.get("outcome", "unavailable") for r in rows)
        stats.append(f"- {path} · p50 {statistics.median(latencies):.0f} ms · {dict(routes)}" if latencies else f"- {path} · all errors")
    output = markdown(reports) + "\n## 延迟与路由\n\n" + "\n".join(stats) + "\n"
    args.out.parent.mkdir(parents=True, exist_ok=True)
    with args.out.open("x") as file:
        file.write(output)
    with args.out.with_suffix(".json").open("x") as file:
        json.dump(reports, file, ensure_ascii=False, indent=2)
    print(output)


if __name__ == "__main__":
    main()

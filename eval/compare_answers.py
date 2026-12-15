"""Replay saved /ask responses under strict and proof-based scoring, without model calls."""

from __future__ import annotations

import argparse
import json
import re
from collections import Counter
from pathlib import Path

from core.retrieval.corpus import load_pages_jsonl
from core.retrieval.documents import load_documents_manifest
from core.text import page_lines
from eval.equivalence import evaluate, load_proofs
from eval.facts import normalize
from eval.fingerprint import sha256_file
from eval.run_retrieval import load_cases


def replay(snapshot: dict, cases: list[dict], pages: dict, proofs: dict, issuers: dict) -> list[dict]:
    records = snapshot["results"]
    by_id = {r["case_id"]: r for r in records}
    expected = {c["case_id"] for c in cases}
    if set(by_id) != expected or len(records) != len(cases) or len(expected) != len(cases):
        raise ValueError("snapshot must contain exactly one response per case")
    rows = []
    for c in cases:
        item = by_id[c["case_id"]]
        if item.get("status") == "error":
            row = {"case_id": c["case_id"], "strict": "error", "status": "error", "reason": "error", "paths": []}
        else:
            row = evaluate(c, item["answer"], pages, proofs, issuers)
        row.update(split=c["split"], type=c["type"], trace_id=item.get("answer", {}).get("trace_id"))
        rows.append(row)
    return rows


def summarize(rows: list[dict]) -> dict:
    def group(items):
        return {"total": len(items), "strict": sum(r["strict"] == "pass" for r in items),
                "proof": sum(r["status"] == "pass" for r in items)}
    groups = {"all": group(rows), "answerable": group([r for r in rows if r["type"] != "negative"])}
    for key in ("split", "type"):
        for label in sorted({r[key] for r in rows}):
            groups[f"{key}/{label}"] = group([r for r in rows if r[key] == label])
    return groups


def markdown(reports: list[dict]) -> str:
    lines = ["# 逐事实证据回放", "", "两种口径使用同一份响应。错误请求计入分母。", ""]
    for report in reports:
        lines.extend([f"## {report['file']}", "",
                      "| 样本 | 总数 | 原严格通过 | 逐事实通过 |", "|---|---:|---:|---:|"])
        for name, counts in report["summary"].items():
            lines.append(f"| {name} | {counts['total']} | {counts['strict']} | {counts['proof']} |")
        counts = Counter(r["reason"] for r in report["results"] if r["status"] != "pass")
        lines.extend(["", "未过逐事实校验的原因包括 " + "、".join(f"{k} {v}" for k, v in counts.items())
                      if counts else "全部通过。", "", "### 同一份响应的判定变化", "",
                      "| 题号 | 严格 | 逐事实 | 原因与证明 |", "|---|---|---|---|"])
        for row in report["results"]:
            if row["strict"] != row["status"]:
                proof = ", ".join(row["paths"]) or row["reason"]
                lines.append(f"| {row['case_id']} | {row['strict']} | {row['status']} | {proof} |")
        lines.append("")
    if len(reports) > 1:
        lines.extend(["## 首末两次响应对比", ""])
        before, after = reports[0]["results"], reports[-1]["results"]
        pairs = list(zip(before, after, strict=True))
        for field, label in (("strict", "原严格"), ("status", "逐事实")):
            added = [a["case_id"] for b, a in pairs if b[field] != "pass" and a[field] == "pass"]
            lost = [a["case_id"] for b, a in pairs if b[field] == "pass" and a[field] != "pass"]
            lines.extend([f"- {label}新增 {len(added)} 题　{'、'.join(added)}",
                          f"- {label}退化 {len(lost)} 题　{'、'.join(lost)}"])
    return "\n".join(lines) + "\n"


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("runs", type=Path, nargs="+")
    parser.add_argument("--cases", type=Path, default=Path("eval/datasets/finance_crossdoc_v1.json"))
    parser.add_argument("--corpus", type=Path, default=Path("data/private/corpus/pages.jsonl"))
    parser.add_argument("--manifest", type=Path, default=Path("data/manifests/documents.json"))
    parser.add_argument("--proofs", type=Path, default=Path("eval/proofs/finance_crossdoc_v1.json"))
    parser.add_argument("--out", type=Path, default=Path("eval-results/finance-comparison.md"))
    args = parser.parse_args()
    outputs = {args.out.resolve(), args.out.with_suffix(".json").resolve()}
    if len(outputs) != 2 or any(f.resolve() in outputs for f in
                               [*args.runs, args.cases, args.corpus, args.manifest, args.proofs]):
        parser.error("use a distinct Markdown output path")
    cases = load_cases(args.cases)
    pages = {(p.document_id, p.page): page_lines(p.text) for p in load_pages_jsonl(args.corpus)}
    docs = load_documents_manifest(args.manifest)
    issuers = {key: normalize(re.split(r"(?:19|20)\d{2}", d.title)[0]) for key, d in docs.items()}
    proofs = load_proofs(args.proofs, args.cases, args.corpus, cases, pages,
                         {key: doc.company for key, doc in docs.items()})
    hashes = {key + "_sha256": sha256_file(getattr(args, key)) for key in ("cases", "corpus", "manifest", "proofs")}
    reports = []
    for path in args.runs:
        snapshot = json.loads(path.read_text())
        fp = snapshot.get("fingerprint") or {}
        for key in ("cases_sha256", "corpus_sha256"):
            if key in fp and fp[key] != hashes[key]:
                raise ValueError(f"{path}: different {key}")
        rows = replay(snapshot, cases, pages, proofs, issuers)
        reports.append({"file": str(path), "sha256": sha256_file(path), "summary": summarize(rows), "results": rows})
    output = markdown(reports)
    args.out.parent.mkdir(exist_ok=True, parents=True)
    args.out.write_text(output)
    args.out.with_suffix(".json").write_text(json.dumps({"inputs": hashes, "runs": reports}, ensure_ascii=False, indent=2) + "\n")
    print(output)


if __name__ == "__main__":
    main()

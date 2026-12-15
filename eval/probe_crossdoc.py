"""Offline evidence diagnostics. Oracle selection uses labels, never for serving."""
import json
from collections import Counter
from pathlib import Path

from core.retrieval.config import load_config
from core.retrieval.corpus import load_pages_jsonl
from core.retrieval.documents import load_documents_manifest
from core.text import page_lines
from eval.run_answer import _citation_matches_evidence, score_answer
from workers.retrieval.pipeline import build_channel


def main():
    cases = json.loads(Path("eval/datasets/finance_crossdoc_v1.json").read_text())
    corpus = Path("data/private/corpus/pages.jsonl")
    pages = {}
    with corpus.open() as stream:
        for p in map(json.loads, stream):
            pages[p["document_id"], p["page"]] = page_lines(p["text"])
    runs = []
    for version in ("", "_v2", "_v3"):
        path = Path(f"eval-results/answer_crossdoc_100_llm{version}.json")
        runs.append({r["case_id"]: r for r in json.loads(path.read_text())["results"]})
    index = build_channel("expanded", load_pages_jsonl(corpus),
                          load_documents_manifest(Path("data/manifests/documents.json")), load_config())
    counts = Counter()
    transitions = Counter()
    failures = Counter()

    def quote(ev):
        lines = pages[ev["document_id"], ev["page"]]
        return dict(ev, quote="\n".join(lines[ev["line_start"]-1:ev["line_end"]]))

    print("failed_case response answer_ok evidence_ok window_rank page_rank unfiltered_window_rank")
    for case in cases:
        key = case["case_id"]
        result = runs[-1][key]
        payload = result["answer"]
        actual = score_answer(case, payload, 0, pages=pages)
        if actual["status"] != result["status"] or actual.get("facts") != result.get("facts"):
            raise ValueError(f"replay mismatch: {key}")
        if case["type"] == "negative":
            continue
        transitions["".join("P" if r[key]["status"] == "pass" else "-" for r in runs)] += 1
        gold = case["gold_evidence"]

        def supports(citations):
            replay = score_answer(case, dict(payload, citations=citations), 0, pages=pages)
            return replay["metrics"]["citation_recall"] == 1 and all(
                f["evidence_match"] for f in replay["facts"])

        if not supports(list(map(quote, gold))):
            print("gold self-check failed", key)
        filters = {"knowledge_base_id": "default"}
        hits = index.search(case["question"], top_k=50, filters={**case.get("filters", {}), **filters})
        unfiltered = index.search(case["question"], top_k=50, filters=filters) if case.get("filters") else hits
        ranks = []
        for mode, ranked in (("window", hits), ("page", hits), ("unfiltered", unfiltered)):
            whole = mode == "page"
            candidates = []
            for rank, h in enumerate(ranked, 1):
                ev = dict(document_id=h.document_id, page=h.page,
                          line_start=1 if whole else h.line_start,
                          line_end=len(pages[h.document_id, h.page]) if whole else h.line_end)
                if not any(_citation_matches_evidence(ev, g) for g in gold):
                    continue
                candidates.append(quote(ev))
                if supports(candidates):
                    break
            else:
                rank = 999
            ranks.append(rank)
            for k in (4, 8, 16, 32, 50):
                if rank <= k:
                    counts[mode, k] += 1
        if result["status"] == "fail":
            a = all(f["answer_match"] for f in actual["facts"])
            e = supports(payload["citations"])
            kind = "fallback" if payload["answer"].startswith("【") else "generated"
            failures[kind, a, e] += 1
            print(key, kind, int(a), int(e), *ranks)
    print("positive outcomes v1/v2/v3", transitions)
    print("failures by response, answer_ok, evidence_ok", failures)
    for mode in ("window", "page", "unfiltered"):
        print(mode, {k: counts[mode, k] for k in (4, 8, 16, 32, 50)})


if __name__ == "__main__":
    main()

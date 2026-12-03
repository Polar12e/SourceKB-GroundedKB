from eval.run_answer import score_answer, summarize_results


POSITIVE_CASE = {
    "case_id": "pos-1",
    "question": "现行住宿上限是多少？",
    "type": "lookup",
    "gold_evidence": [
        {"document_id": "policy-1", "page": 1, "line_start": 3, "line_end": 4}
    ],
    "expected": {"value": "500", "unit": "元"},
    "split": "dev",
}

NEGATIVE_CASE = {
    "case_id": "neg-1",
    "question": "员工购车补贴上限是多少？",
    "type": "negative",
    "gold_evidence": [],
    "split": "holdout",
}


def test_score_positive_answer_with_comma_formatted_value() -> None:
    case = dict(POSITIVE_CASE)
    case["expected"] = {"value": "120000", "unit": "千元"}
    payload = {
        "answer": "营业收入为 120,000 千元。",
        "status": "ok",
        "citations": [
            {
                "document_id": "policy-1",
                "page": 1,
                "line_start": 3,
                "line_end": 4,
                "quote": "120,000 千元",
            }
        ],
        "trace_id": "t1",
    }

    res = score_answer(case, payload, 12.5)
    assert res["status"] == "pass"
    assert res["metrics"]["citation_precision"] == 1.0
    assert res["metrics"]["citation_recall"] == 1.0
    assert res["metrics"]["faithfulness"] == 1.0
    assert res["metrics"]["abstention"] == 1.0


def test_score_negative_abstention_and_false_answer() -> None:
    abstained = score_answer(
        NEGATIVE_CASE,
        {
            "answer": "【未检索到可引用的证据，已拒答】",
            "status": "insufficient_evidence",
            "citations": [],
            "trace_id": "t2",
        },
        5.0,
    )
    assert abstained["status"] == "pass"
    assert abstained["metrics"]["abstention"] == 1.0

    false_answer = score_answer(
        NEGATIVE_CASE,
        {
            "answer": "购车补贴为 1000 元",
            "status": "ok",
            "citations": [
                {
                    "document_id": "other",
                    "page": 1,
                    "line_start": 1,
                    "line_end": 1,
                    "quote": "unrelated",
                }
            ],
            "trace_id": "t3",
        },
        8.0,
    )
    assert false_answer["status"] == "fail"
    assert false_answer["metrics"]["abstention"] == 0.0

    summary = summarize_results([POSITIVE_CASE, NEGATIVE_CASE], [abstained, false_answer])
    assert summary["false_answer_rate"] == 1.0
    assert summary["abstention_recall"] == 0.0

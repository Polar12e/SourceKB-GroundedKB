"""Adversarial regressions using real fixture ranges and verbatim quotations."""

import json
from pathlib import Path

import pytest

from core.text import page_lines
from eval.run_answer import score_answer

ROOT = Path(__file__).resolve().parents[1]
CASES = {
    case["case_id"]: case
    for case in json.loads((ROOT / "datasets/enterprise_kb_v2.json").read_text())
}
PAGES = {
    (page["document_id"], page["page"]): page_lines(page["text"])
    for page in map(json.loads, (ROOT / "fixtures/enterprise_v2_pages.jsonl").read_text().splitlines())
}


def payload(case, text):
    citations = [
        {**ev, "quote": "\n".join(PAGES[ev["document_id"], ev["page"]][ev["line_start"] - 1:ev["line_end"]])}
        for ev in case["gold_evidence"]
    ]
    return {"status": "ok", "citations": citations, "answer": text, "trace_id": "test"}


@pytest.mark.parametrize(("key", "good", "bad"), [
    ("v2-q01", "一线城市为700元，二线城市为520元。", "一线城市为700元，二线城市为999元。"),
    ("v2-q01", "一线城市700元，二线城市520元。", "一线城市520元，二线城市700元。"),
    ("v2-q03", "财务负责人与分管副总裁共同书面审批", "财务负责人审批"),
    ("v2-q08", "2025年营业收入为150,000.00千元。", "2025年营业收入为150,000万元。"),
    ("v2-q08", "二零二五年营业收入150000千元", "2024年营业收入150000千元"),
    ("v2-q08", "2025年营业收入150000千元", "2025年净利润150000千元"),
    ("v2-q09", "同比增长25.00％", "同比增长125％"),
    ("v2-q09", "同比增长25%", "同比增长-25%"),
    ("v2-q11", "门槛为3,000千元", "门槛为13,000千元"),
    ("v2-q18", "每晚提高200元", "每晚降低200元"),
])
def test_all_required_facts(key, good, bad):
    case = CASES[key]
    assert score_answer(case, payload(case, good), 1, pages=PAGES)["status"] == "pass"
    failed = score_answer(case, payload(case, bad), 1, pages=PAGES)
    assert failed["status"] == "fail"
    assert failed["metrics"]["fact_accuracy"] < 1


def test_require_both_operands_and_check_verbatim_quote():
    case = CASES["v2-q11"]
    answer = payload(case, "门槛为3000千元")
    answer["citations"].pop()
    result = score_answer(case, answer, 1, pages=PAGES)
    assert result["metrics"]["citation_recall"] == .5
    assert result["facts"][0] == {"name": "董事会比例门槛", "answer_match": True, "evidence_match": False}
    answer = payload(case, "门槛为3000千元")
    answer["citations"][0]["quote"] += "伪造"
    assert score_answer(case, answer, 1, pages=PAGES)["status"] == "fail"


def test_mislabeled_calculation_is_a_dataset_error():
    case = json.loads(json.dumps(CASES["v2-q11"]))
    case["expected"]["facts"][0]["value"] = "9000"
    with pytest.raises(ValueError, match="calculation"):
        score_answer(case, payload(case, "9000千元"), 1, pages=PAGES)


def test_markdown_table_binds_amount_to_column():
    case = CASES["v2-q01"]
    table = "\n".join(PAGES["pol-travel-2026", 1][3:7])
    assert score_answer(case, payload(case, table), 1, pages=PAGES)["status"] == "pass"
    swapped = table.replace("700 | 150", "150 | 700")
    assert score_answer(case, payload(case, swapped), 1, pages=PAGES)["status"] == "fail"


def test_bind_correct_period_and_respective_lists():
    case = CASES["v2-q08"]
    bad = "2025年营业收入120000千元，2024年为150000千元。"
    assert score_answer(case, payload(case, bad), 1, pages=PAGES)["status"] == "fail"
    case = CASES["v2-q01"]
    for amounts, expected in [("700元、520元", "pass"), ("520元、700元", "fail")]:
        answer = payload(case, "一线城市和二线城市分别为" + amounts)
        assert score_answer(case, answer, 1, pages=PAGES)["status"] == expected


def test_hard_negative_invalidates_even_an_otherwise_correct_answer():
    case = CASES["v2-q08"]
    answer = payload(case, "2025年营业收入150000千元")
    extra = case["hard_negatives"][0]
    answer["citations"].append({
        **extra,
        "quote": "\n".join(PAGES[extra["document_id"], extra["page"]][extra["line_start"] - 1:extra["line_end"]]),
    })
    assert score_answer(case, answer, 1, pages=PAGES)["status"] == "fail"


def test_traditional_units_multi_column_and_wrapped_lines():
    local_pages = {
        ("rpt", 1): [
            "(除特别注明外，金额单位为人民币千元)",
            "项目 2024年 2023年",
            "研发投入金额（千元）   16,232,771  14,583,311",
            "减：营业成本 (299,584,935) (276,409,404)",
            "2025年年度收入人民币331亿",
            "元，折合8吋月产能80.6萬片。",
        ],
        ("rpt", 2): [
            "（百萬計，另有指明者除外）",
            "微信月活",
            "1,418",
            "1,385",
        ],
    }
    case = {
        "case_id": "trad-multicolumn",
        "question": "提取研发投入、营业成本、年度收入、月产能与微信MAU",
        "type": "lookup",
        "gold_evidence": [
            {"document_id": "rpt", "page": 1, "line_start": 3, "line_end": 6},
            {"document_id": "rpt", "page": 2, "line_start": 1, "line_end": 3},
        ],
        "expected": {"facts": [
            {"name": "研发投入", "value": "16232771", "unit": "千元", "evidence_index": 0},
            {"name": "营业成本", "value": "299584935", "unit": "千元", "evidence_index": 0},
            {"name": "年度收入", "value": "331", "unit": "亿元", "evidence_index": 0},
            {"name": "月产能", "value": "80.6", "unit": "万片", "evidence_index": 0},
            {"name": "微信MAU", "value": "1418", "unit": "百万", "evidence_index": 1},
        ]},
        "split": "dev",
    }
    citations = [
        {"document_id": "rpt", "page": 1, "line_start": 3, "line_end": 6, "quote": "\n".join(local_pages[("rpt", 1)][2:6])},
        {"document_id": "rpt", "page": 2, "line_start": 1, "line_end": 3, "quote": "\n".join(local_pages[("rpt", 2)][0:3])},
    ]
    ans = {
        "status": "ok",
        "citations": citations,
        "answer": "研发投入16232771千元，营业成本299584935千元，年度收入331亿元，月产能80.6万片，微信MAU 1418百万。",
    }
    assert score_answer(case, ans, 1, pages=local_pages)["status"] == "pass"


def test_margin_pct_and_ratio_pct_calculations():
    local_pages = {
        ("fin", 1): [
            "(除特别注明外，金额单位为人民币千元)",
            "营业收入 407,149,600",
            "减：营业成本 (299,584,935)",
            "资产总计 604,351,853",
            "负债合计 376,684,462",
        ],
    }
    case = {
        "case_id": "calc-margin-ratio",
        "question": "毛利率与资产负债率",
        "type": "lookup",
        "gold_evidence": [{"document_id": "fin", "page": 1, "line_start": 2, "line_end": 5}],
        "expected": {"facts": [
            {
                "name": "毛利率",
                "value": "26.42%",
                "unit": "%",
                "calculation": {
                    "operation": "margin_pct",
                    "operands": [
                        {"value": "407149600", "unit": "千元", "evidence_index": 0},
                        {"value": "299584935", "unit": "千元", "evidence_index": 0},
                    ],
                },
            },
            {
                "name": "资产负债率",
                "value": "62.33%",
                "unit": "%",
                "calculation": {
                    "operation": "ratio_pct",
                    "operands": [
                        {"value": "376684462", "unit": "千元", "evidence_index": 0},
                        {"value": "604351853", "unit": "千元", "evidence_index": 0},
                    ],
                },
            },
        ]},
        "split": "dev",
    }
    citations = [
        {"document_id": "fin", "page": 1, "line_start": 2, "line_end": 5, "quote": "\n".join(local_pages[("fin", 1)][1:5])},
    ]
    good = {"status": "ok", "citations": citations, "answer": "毛利率为26.42%，资产负债率为62.33%。"}
    bad = {"status": "ok", "citations": citations, "answer": "毛利率为26.41%，资产负债率为62.33%。"}
    assert score_answer(case, good, 1, pages=local_pages)["status"] == "pass"
    assert score_answer(case, bad, 1, pages=local_pages)["status"] == "fail"

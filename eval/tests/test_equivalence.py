"""Synthetic, label-independent controls for proof replay and strict scoring."""
import json
from decimal import Decimal

import pytest

from eval.compare_answers import replay, summarize
from eval.equivalence import Source, compile_proofs, convert, evaluate, load_proofs
from eval.run_answer import score_answer


def span(doc="a", page=1, start=1, end=1):
    return dict(document_id=doc, page=page, line_start=start, line_end=end)


def quote(pages, ev):
    lines = pages[ev["document_id"], ev["page"]]
    return {**ev, "quote": "\n".join(lines[ev["line_start"] - 1:ev["line_end"]])}


def sample(answer, *, primary=False):
    pages = {("a", 1): ["2033年销售收入为14亿元", "无关资料"],
             ("a", 2): ["单位：百万元", "销售收入 1,418 980", "另一指标 1,417 979"]}
    case = dict(case_id="test", question="甲集团2033年销售收入是多少？", type="lookup",
                gold_evidence=[span()], split="holdout", hard_negatives=[span(page=1, start=2, end=2)],
                expected={"facts": [dict(name="收入", subject="销售收入", value="14", unit="亿元")]})
    source = dict(doc="a", page=2, line=2, header=1, unit="百万元")
    proofs = compile_proofs([dict(case="test", fact=0, sources=[source])], [case], pages)
    ev = span() if primary else span(page=2, start=2, end=2)
    payload = dict(status="ok", citations=[quote(pages, ev)], answer=answer)
    return case, payload, pages, proofs, {"a": "甲集团", "b": "乙集团"}


@pytest.mark.parametrize("answer,expected", [
    ("甲集团2033年销售收入为1,418百万元。", "pass"),
    ("甲集团2033年销售收入为14.18亿元。", "pass"),
    ("甲集团2033年销售收入为人民币14.2亿元。", "pass"),
    ("2033年销售收入约14亿元。", "pass"),
    ("2033年销售收入为14.17亿元。", "fail"),
    ("2033年销售收入为14.181亿元。", "fail"),
    ("2033年销售收入为14.18亿美元。", "fail"),
    ("2033年销售收入为1418万元。", "fail"),
    ("2033年销售收入为-14.18亿元。", "fail"),
    ("乙集团2033年销售收入为14.18亿元。", "fail"),
    ("甲集团2032年销售收入为14.18亿元。", "fail"),
    ("2033年毛利率为14.18%。", "fail"),
    ("2033年销售收入为14.18亿元（15 − 1.32 = 14.18）。", "fail"),
    ("【LLM 调用未通过校验，以下为抽取式回答】\n销售收入14.18亿元", "fail"),
])
def test_alternative_proof(answer, expected):
    row = evaluate(*sample(answer))
    assert row["status"] == expected
    assert row["strict"] == "fail"


def test_exact_money_conversion_requires_right_currency_and_preserves_primary_score():
    args = sample("销售收入1400百万元", primary=True)
    assert evaluate(*args)["paths"] == ["unit"]
    assert evaluate(*sample("销售收入1401百万元", primary=True))["status"] == "fail"
    assert convert(Decimal("42"), "千港元", "万元") is None
    assert convert(Decimal("42"), "%", "个百分点") is None
    assert convert(Decimal("42"), "万片", "人") is None
    assert convert(Decimal("42"), "千美元", "万美元") == Decimal("4.2")


@pytest.mark.parametrize("bad", ["quote", "hard", "offset", "status"])
def test_original_integrity_guards_apply_to_alternatives(bad):
    args = sample("销售收入14.18亿元")
    case, payload, pages, *_ = args
    if bad == "quote":
        payload["citations"][0]["quote"] += "虚构"
    elif bad == "hard":
        payload["citations"].append(quote(pages, case["hard_negatives"][0]))
    elif bad == "offset":
        payload["citations"] = [quote(pages, span(page=2, start=3, end=3))]
    else:
        payload["status"] = "conflicting_evidence"
    assert evaluate(*args)["status"] == "fail"


def test_invalid_labels_are_rejected_before_scoring():
    case, _, pages, *_ = sample("")
    for data in [
        dict(doc="a", page=2, line=2, header=1, unit="千元"),
        dict(doc="a", page=2, line=2, header=1, unit="百万元", number=2),
        dict(doc="a", page=2, line=2, unit="百万元"),
        dict(doc="a", page=2, line=2, header=3, unit="百万元"),
        dict(doc="b", page=2, line=2, header=1, unit="百万元"),
    ]:
        with pytest.raises(ValueError):
            compile_proofs([dict(case="test", fact=0, sources=[data])], [case], pages)
    with pytest.raises(ValueError):
        compile_proofs([dict(case="test", fact=0, sources=[])], [case], pages)


def test_wrapped_unit_requires_both_lines():
    s = Source(doc="a", page=1, line=1, unit="万元", wrap=True)
    assert s.read({("a", 1): ["年度金额为412", "万元"]}, {"value": "412", "unit": "万元"}) == 412
    assert not s.covered([span()])
    assert s.covered([span(end=2)])


def test_both_operands_from_one_table_and_different_rounding_orders():
    pages = {("a", 1): ["现金12亿元"], ("b", 1): ["现金9亿元"],
             ("a", 2): ["单位：百万元", "现金 1,248", "上期 854"]}
    operands = [dict(value="12", unit="亿元", evidence_index=0), dict(value="9", unit="亿元", evidence_index=1)]
    case = dict(case_id="calc", type="compare", question="现金相差多少亿元？", split="dev",
                gold_evidence=[span(), span("b")], expected={"facts": [
                    dict(name="差额", value="3", unit="亿元", calculation=dict(operation="difference", operands=operands))
                ]})
    sources = [dict(doc="a", page=2, unit="百万元", line=i, header=1) for i in (2, 3)]
    labels = [dict(case="calc", fact=0, sources=sources)]
    with pytest.raises(ValueError, match="issuer"):
        compile_proofs(labels, [case], pages, {"a": "甲", "b": "乙"})
    paths = compile_proofs(labels, [case], pages, {"a": "甲", "b": "甲"})
    payload = dict(status="ok", answer="现金相差3.94亿元。", citations=[quote(pages, span(page=2, start=2, end=3))])
    assert evaluate(case, payload, pages, paths, {})["status"] == "pass"
    for bad in ("差额3.93亿元", "差额-3.94亿元", "差额3.94亿美元", "差额3.94亿元（12-8.54=3.94）"):
        assert evaluate(case, dict(payload, answer=bad), pages, paths, {})["status"] == "fail"
    payload["citations"] = [quote(pages, span(page=2, start=2, end=2))]
    assert evaluate(case, payload, pages, paths, {})["status"] == "fail"


def test_alias_and_repeated_label_do_not_swap_subjects():
    pages = {("a", 1): ["研发人员 120人，博士 7人。"]}
    case = dict(case_id="pair", type="table", question="研发人员、博士人数", gold_evidence=[span()],
                expected={"facts": [dict(name=s, subject=s, value=v, unit="人")
                                    for s, v in [("研发人员", "120"), ("博士", "7")]]})
    payload = dict(status="ok", citations=[quote(pages, span())])
    for good in ("研发人员报告中研发人员数量120人，博士7人。", "研究开发人员和博士分别为120人、7人。"):
        assert evaluate(case, dict(payload, answer=good), pages, {}, {})["status"] == "pass"
    for bad in ("研发人员7人，博士120人。", "研究开发人员和博士分别为7人、120人。"):
        assert evaluate(case, dict(payload, answer=bad), pages, {}, {})["status"] == "fail"


def test_missing_or_duplicate_cases_and_errors(tmp_path):
    c, p, pages, paths, issuers = sample("销售收入14亿元", primary=True)
    r = score_answer(c, p, 0, pages=pages)
    for rows in ([], [r, r]):
        with pytest.raises(ValueError):
            replay({"results": rows}, [c], pages, paths, issuers)
    rows = replay({"results": [{"case_id": c["case_id"], "status": "error"}]}, [c], pages, paths, issuers)
    assert summarize(rows)["all"] == dict(total=1, strict=0, proof=0)
    file = tmp_path / "proofs.json"
    file.write_text(json.dumps({"version": 1, "cases_sha256": "stale"}))
    with pytest.raises(ValueError, match="revalidate"):
        load_proofs(file, file, file, [c], pages)


@pytest.mark.parametrize("modifier", ["并非", "不等于", "超过", "不足", "不是"])
def test_negated_or_bounded_quantity_is_not_an_exact_claim(modifier):
    args = sample(f"销售收入{modifier}14亿元", primary=True)
    assert evaluate(*args)["reason"] in {"qualified_value", "negation"}
    assert evaluate(*sample(f"销售收入{modifier}14.18亿元"))["status"] == "fail"


def test_missing_corpus_fails_closed():
    case, payload, _, paths, issuers = sample("销售收入14亿元", primary=True)
    with pytest.raises(ValueError, match="source pages"):
        evaluate(case, payload, None, paths, issuers)

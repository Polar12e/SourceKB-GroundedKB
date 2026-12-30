"""Layout and provenance controls for the offline compiler, without private data."""
import hashlib

import pytest

from scripts.build_financial_facts import extract

DOC = dict(document_id="sample", company="test", year=2032, doc_type="annual_report")
TABLE = """2032年度合并及公司利润表
(除特别注明外，金额单位为人民币千元)
项目 附注 2032年度 2031年度 2032年度 2031年度
合并 合并 公司 公司
(经重列)
其中：营业收入
四(10),
十八(1) 1,200   1,000 90 70
减：营业成本 四(10) (810) (700) (65) (50)"""


def test_column_identity_and_restated_basis():
    facts = extract(DOC, 7, TABLE)
    assert [(f["period"], f["value"], f["basis"]) for f in facts] == [
        ("2032年", "1200", "reported"), ("2031年", "1000", "restated"),
        ("2032年", "810", "reported"), ("2031年", "700", "restated")]
    assert facts[-1]["digest"] == hashlib.sha256(TABLE.encode()).hexdigest()
    assert facts[-1]["page"] == 7
    assert len(extract(DOC, 7, TABLE.replace("(经重列)", "附注"))) == 2


@pytest.mark.parametrize("before,after", [
    ("合并 合并 公司 公司", "公司 公司 合并 合并"),
    ("人民币千元", "千美元"), ("2032年度 2031年度", "2031年度 2032年度"),
    ("合并及公司利润表", "公司利润表"),
])
def test_ambiguous_header_is_not_indexed(before, after):
    assert not extract(DOC, 8, TABLE.replace(before, after))


def test_split_disclosure_and_source_lines():
    text = "概览\n全年销售\n收入为18.2亿美元。\n新业务上升。"
    fact, = extract(DOC, 9, text)
    assert (fact["start"], fact["end"], fact["value"], fact["unit"]) == (2, 3, "18.2", "亿美元")
    assert not extract(DOC, 9, text.replace("全年", "上半年"))
    assert not extract(DOC, 9, text.replace("18.2", "18..2"))


def test_vertical_quarter_vs_half_year():
    doc = dict(DOC, doc_type="interim_report")
    table = "2032年第二季度\n未经审核\n截至下列日期止三个月\n2032年\n六月三十日\n2031年\n六月三十日\n同比变动\n(人民币百万元,另有指明者除外)\n收入\n208\n160\n30%"
    fact, = extract(doc, 2, table)
    assert (fact["period"], fact["value"]) == ("2032年第二季度", "208")
    assert not extract(doc, 2, table.replace("三个月", "六个月"))
    assert not extract(doc, 2, table.replace("208\n", ""))

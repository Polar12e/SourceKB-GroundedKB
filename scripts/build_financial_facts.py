"""Compile reviewed financial disclosure layouts into a private, immutable fact snapshot."""
import argparse
import hashlib
import json
import os
import re
import tempfile
import unicodedata
from pathlib import Path

from zhconv import convert

from core.text import page_lines


def canonical(line):
    text = convert(unicodedata.normalize("NFKC", line), "zh-hans")
    text = re.sub(r"[〇零一二三四五六七八九]{4}(?=年)",
                  lambda m: m[0].translate(str.maketrans("〇零一二三四五六七八九", "00123456789")), text)
    text = re.sub(r"(?<=\d),(?=\d{3}(?!\d))", "", text)
    return re.sub(r"(?<!\d) | (?!\d)", "", " ".join(text.lower().split()))


def extract(doc, page, raw):
    """Use only complete rows and period-specific disclosures. Never infer a column by value."""
    lines = page_lines(raw)
    rows = list(map(canonical, lines))
    text = "\n".join(rows)
    y = str(doc["year"])
    annual = doc["doc_type"] == "annual_report"
    period = y + ("年" if annual else "年上半年")
    result = []

    def add(metric, value, unit, start, end, when=period, basis="reported", primary=False):
        if not re.fullmatch(r"\d{1,18}(?:\.\d{1,8})?", value):
            return
        quote = "\n".join(lines[start:end+1])
        if len(quote) > 2000:
            return
        result.append(dict(doc=doc["document_id"], company=doc["company"], year=doc["year"],
                           kind=doc["doc_type"], metric=metric, period=when, basis=basis,
                           value=value, unit=unit, primary=primary, page=page, start=start+1, end=end+1,
                           digest=hashlib.sha256(quote.encode()).hexdigest()))

    def inline(pattern, metric, unit):
        for match in re.finditer(pattern, text):
            add(metric, match[1].replace("\n", ""), unit, text.count("\n", 0, match.start()),
                text.count("\n", 0, match.end()))

    if annual:
        inline(r"全年(?:实现)?销售\n?收入(?:为|达)(\d+(?:\.\d+)?)亿美元", "销售收入", "亿美元")
        inline(r"全年(?:实现)?销售收入人民币(\d+(?:\.\d+)?)亿元", "销售收入", "亿元")
        inline(y+r"年末[^。]{0,65}折合8吋(?:标准逻辑)?月产\n?能达到(\d+(?:\.\d+)?)万片", "折合8吋月产能", "万片")
        inline(y+r"年12\n?月31日,我们的研发人(?:员)?共(\d+)人", "研发人员", "人")
        inline(r"截至"+y+r"年十二月三十一日止年度的销售及市场推广开支同比增长[\d.]+%至人民币(\d+)亿\n?元",
               "销售及市场推广开支", "亿元")
        inline(y+r"年"+str(int(y)-1)+r"年变动比例\n研发人员数量\(人\)(\d+) \d+", "研发人员", "人")
    date = "十二月三十一日" if annual else "六月三十日"
    inline(r"于"+y+"年"+date+r",本集团的现金净额为人民币(\d+)亿元", "现金净额", "亿元")
    inline(period+r",集[团围]经调整净利润为人民(?:币)?\n?(\d+)亿元", "经调整净利润", "亿元")
    target = y + ("年12月31日止年度" if annual else "年上半年")
    for label, metric in [(r"期间利润", "期间利润"), (r"研发开?支", "研发开支"), (r"销售及推广开?支", "销售及推广开支"),
                          ("智能电动汽车及ai等创新业务分部收入", "智能电动汽车及AI等创新业务分部收入")]:
        inline(r"(?:^|(?<=\n))(?:基于上文所述,)?"+label+r"由[^。\n]{1,65}至(?:截至)?"+target+
               r"的人民[币整]?\n?(\d+(?:\.\d+)?)\n?亿\n?元", metric, "亿元")

    # Vertical PDF tables. Require exact column labels and the entire numeric row.
    def vertical(header, count, col, when, labels, unit, tail=None, primary=False, depth=45):
        for m in re.finditer(header, text):
            first = text.count("\n", 0, m.start())
            begin = text.count("\n", 0, m.end()) + 1
            for i in range(begin, min(begin + depth, len(rows)-count)):
                if rows[i] not in labels:
                    continue
                cells = rows[i+1:i+1+count]
                if all(re.fullmatch(r"\d+", cell) for cell in cells) and (not tail or
                         i+count+1 < len(rows) and re.fullmatch(tail, rows[i+count+1])):
                    metric = "本公司权益持有人应占盈利" if rows[i] == "本公司权益持有人" else rows[i]
                    add(metric, cells[col], unit, first, i+count, when, primary=primary)
    income = {"收入", "毛利", "经营盈利", "本公司权益持有人应占盈利"}
    if annual:
        vertical(r"截至十二月三十一日止年度\n"+y+r"年\n\d{4}年\n\(人民币百万元\)",
                 2, 0, period, income | {"本公司权益持有人"}, "百万元", primary=True)
        vertical(r"利润表及现金流量表相关科目变动分析表\n千美元\n截至12月31日止\n"+y+
                 r"年\n\d{4}年\n\d{4}年较\d{4}年\(%\)", 2, 0, period, {"收入"}, "千美元", r"[-\d.]+", primary=True)
        vertical(r"\(以千美元计值\)\n[^\n]+\n合并财务状况表\n于"+y+r"年12月31日\n\d+\n附注\n"+
                 y+r"年\n\d{4}年\n资产", 2, 0, period, {"总资产"}, "千美元", primary=True, depth=92)
        years = "\n".join(str(i)+"年" for i in range(int(y)-4, int(y)+1))
        vertical("简明综合全面收益表\n截至十二月三十一日止年度\n"+years+r"(?:\n人民币百万元){5}",
                 5, 4, period, income, "百万元")
        vertical(y+r"年第四季与\d{4}年第四季的比较数字:\n未经审核\n截至下列日期止三个月\n"+
                 y+r"年\n十二月三十一日\n\d{4}年\n十二月三十一日\n\(人民币百万元\)",
                 2, 0, y+"年第四季度", income, "百万元")
        vertical(r"主要会计数据\n千美元\n截至12月31日止年度\n"+y+
                 r"年\n\d{4}年\n[^\n]+\n[^\n]+\n\d{4}年", 2, 0, period, {"收入", "总资产"}, "千美元",
                 r"[-\d.]+")
    else:
        vertical(y+r"年第二季与\d{4}年第二季的比较数字:\n未经审核\n截至下列日期止三个月\n"+
                 y+r"年\n六月三十日\n\d{4}年\n六月三十日\n\(人民币百万元\)",
                 2, 0, y+"年第二季度", income | {"本公司权益持有人"}, "百万元", primary=True)
        for suffix, months in [("第二季度", "三"), ("上半年", "六")]:
            vertical(y+"年"+suffix+r"\n未经审核\n截至下列日期止"+months+r"个月\n"+y+
                     r"年\n六月三十日\n\d{4}年\n六月三十日\n同比变动(?:\n\d{4}年\n三月三十一日\n环比变动)?"+
                     r"\n\(人民币百万元,另有指明者除外\)", 2, 0, y+"年"+suffix, income, "百万元", r"-?[\d.]+%")
    if annual:
        prev = str(int(y)-1)
        for i, line in enumerate(rows):
            if (line in {"合并及公司资产负债表", "合并及公司资产负债表(续)"} and i+5 < len(rows)
                    and rows[i+1] == y+"年12月31日" and "金额单位为人民币千元" in rows[i+2]
                    and rows[i+3].endswith((y+"年"+prev+"年")*2)
                    and rows[i+4] == "12月31日"*4 and rows[i+5] == "合并合并公司公司"):
                for j in range(i+6, min(i+54, len(rows))):
                    m = re.fullmatch(r"(资产总计|负债合计)(\d+) \d+ \d+ \d+", rows[j])
                    if m:
                        metric = "总资产" if m[1] == "资产总计" else "总负债"
                        add(metric, m[2], "千元", i, j, primary=True)
            if line == y+"年度合并及公司利润表" and i+3 < len(rows) and "金额单位为人民币千元" in rows[i+1] and (
                rows[i+2] == "项目附注"+(y+"年度"+prev+"年度")*2 and rows[i+3] == "合并合并公司公司"
            ):
                for j in range(i+4, min(i+54, len(rows))):
                    if rows[j] == "归属于母公司股东的" and j+1 < len(rows):
                        m = re.fullmatch(r"净利润(\d+) \d+ \d+ \d+", rows[j+1])
                        if m:
                            add("归属于母公司股东的净利润", m[1], "千元", i, j+1, primary=True)
                    if rows[j] == "其中:营业收入" and j+2 < len(rows):
                        m = re.fullmatch(r"[一二三四五六七八九十]+\(\d+\)(\d+) (\d+) \d+ \d+", rows[j+2])
                        if m:
                            add("营业收入", m[1], "千元", i, j+2)
                            if rows[i+4] == "(经重列)":
                                add("营业收入", m[2], "千元", i, j+2, prev+"年", "restated")
                    m = re.fullmatch(r"减:营业成本[一二三四五六七八九十]+\(\d+\)\((\d+)\)\((\d+)\)(?:\(\d+\)){2}", rows[j])
                    if m:
                        add("营业成本", m[1], "千元", i, j)
                        if rows[i+4] == "(经重列)":
                            add("营业成本", m[2], "千元", i, j, prev+"年", "restated")
            if line == y+"年12月31日"+prev+"年12月31日" and i+2 < len(rows):
                headers = [k for k in range(i) if "金额单位为人民币千元" in rows[k]]
                if len(headers) == 1 and "本集团的资产负债率" in "".join(rows[max(0, i-4):i]):
                    for j in (i+1, i+2):
                        m = re.fullmatch(r"(总资产|总负债)(\d+) \d+", rows[j])
                        if m:
                            add(m[1], m[2], "千元", headers[0], j)
    return result


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--corpus", type=Path, default=Path("data/private/corpus/pages.jsonl"))
    parser.add_argument("--manifest", type=Path, default=Path("data/manifests/documents.json"))
    parser.add_argument("--out", type=Path, default=Path("data/private/facts/index.json"))
    args = parser.parse_args()
    docs = {d["document_id"]: d for d in json.loads(args.manifest.read_text())
            if d.get("doc_type") in {"annual_report", "interim_report"} and d.get("company") and d.get("year")}
    facts = []
    with args.corpus.open() as stream:
        for line in stream:
            page = json.loads(line)
            if doc := docs.get(page["document_id"]):
                facts.extend(extract(doc, page["page"], page["text"]))
    # Prefer formal statements over highlights when both have the same value.
    # Keep conflicting values so the Agent can reject ambiguous lookups.
    facts.sort(key=lambda f: not f["primary"])
    for fact in facts:
        del fact["primary"]
    if not facts or args.out.resolve() in {args.corpus.resolve(), args.manifest.resolve()}:
        parser.error("no matching disclosures or invalid output path")
    args.out.parent.mkdir(parents=True, exist_ok=True, mode=0o700)
    with tempfile.NamedTemporaryFile(mode="w", dir=args.out.parent, delete=False) as out:
        json.dump({"version": 1, "facts": facts}, out, ensure_ascii=False, indent=2)
    os.chmod(out.name, 0o644)  # read-only container bind mount, non-root Agent
    os.replace(out.name, args.out)
    print(f"{len(facts)} facts from {len({f['doc'] for f in facts})} reports")


if __name__ == "__main__":
    main()

"""Deterministic checks for annotated claims, quantities and their source lines."""

from __future__ import annotations

import re
import unicodedata
from decimal import Decimal, ROUND_HALF_UP

from core.text import page_lines

try:
    from zhconv import convert as _to_simplified
except ImportError:  # pragma: no cover - dependency is in retrieval requirements
    _to_simplified = None

_NUMBER = re.compile(r"(?<![\d.])(?<![+\-])[+\-]?\d+(?:\.\d+)?(?![\d.])")
_YEAR = re.compile(r"[一二三四五六七八九零〇]{4}(?=年|版)")
_DIGITS = str.maketrans("零〇一二三四五六七八九", "00123456789")
_TRADITIONAL = str.maketrans({"億": "亿", "萬": "万", "單": "单", "幣": "币"})
_CLAUSE = re.compile(r"[。;\n]")
_PERIOD = re.compile(r"(?<!\d)\d{4}(?=年|版)")


def normalize(text: str) -> str:
    text = unicodedata.normalize("NFKC", text).replace("−", "-")
    if _to_simplified is not None:
        text = _to_simplified(text, "zh-hans")
    else:
        text = text.translate(_TRADITIONAL)
    text = text.lower()
    text = _YEAR.sub(lambda m: m[0].translate(_DIGITS), text)
    text = re.sub(r"(?<=\d),(?=\d{3}(?!\d))", "", text)
    text = re.sub(r"[ \t\r\u3000]+", " ", text)
    return re.sub(r"(?<!\d) | (?!\d)", "", text)


def numeric(fact: dict) -> tuple[Decimal, str] | None:
    value = normalize(str(fact["value"]))
    unit = normalize(fact.get("unit", ""))
    if value.endswith("%"):
        value, unit = value[:-1], unit or "%"
    return (Decimal(value), unit) if _NUMBER.fullmatch(value) else None


def contains(text: str, fact: dict, *, allow_header: bool = False) -> bool:
    quantity = numeric(fact)
    if quantity is None:
        value = normalize(str(fact["value"]))
        return bool(value) and re.search(r"(?<!非)(?<!不是)(?<!无需)" + re.escape(value), text) is not None
    number, unit = quantity
    for match in _NUMBER.finditer(text):
        if Decimal(match[0]) != number:
            continue
        rest = text[match.end():]
        if not unit or rest.startswith(unit) or rest[:len(unit) + 1].replace("\n", "", 1).startswith(unit):
            return True
        if allow_header and (
            not rest
            or rest[0] in {"|", "\n", ")"}
            or (rest[0] == " " and (len(rest) == 1 or rest[1].isdigit() or rest[1] in "+-\n("))
        ):
            return True
    return False


def matches_answer(answer: str, fact: dict, subjects: set[str]) -> bool:
    # Bind values to the nearest labelled subject, including same-sentence lists.
    subject = normalize(fact.get("subject", ""))
    period = fact.get("period")
    header = []
    for clause in _CLAUSE.split(normalize(answer)):
        if not clause:
            continue
        if clause.startswith("|"):
            cells = clause.strip("|").split("|")
            if not header:
                header = cells
                continue
            if subject and subject not in cells[0]:
                continue
            if period and period not in clause:
                continue
            unit = fact.get("unit", "")
            column = fact.get("column", "")
            for label, cell in zip(header, cells):
                if column and column not in label:
                    continue
                if contains(cell, fact, allow_header=bool(unit and unit in label)):
                    return True
            continue
        header = []
        if period:
            # Do not credit another year's value from the same sentence.
            periods = list(_PERIOD.finditer(clause))
            segments = [
                clause[m.start():periods[i+1].start() if i+1 < len(periods) else None]
                for i, m in enumerate(periods) if m[0] == period
            ]
            if not segments:
                continue
            clause = segments[0]
        if subject:
            if "分别" in clause and len(subjects) > 1:
                labels, values = clause.split("分别", 1)
                ordered = sorted((labels.index(s), s) for s in subjects if s in labels)
                amounts = list(_NUMBER.finditer(values))
                if len(ordered) == len(subjects) == len(amounts):
                    position = [s for _, s in ordered].index(subject)
                    stop = amounts[position+1].start() if position+1 < len(amounts) else None
                    if contains(values[amounts[position].start():stop], fact):
                        return True
                    continue
            start = clause.find(subject)
            if start < 0:
                continue
            tail = clause[start + len(subject):]
            end = min((tail.index(s) for s in subjects if s in tail), default=len(tail))
            clause = tail[:end]
        if contains(clause, fact):
            return True
    return False


def source_lines(citation: dict, evidence: dict) -> str:
    """Return only quoted lines inside the annotated range, never adjacent values."""
    key = (citation["document_id"], citation["page"])
    if key != (evidence["document_id"], evidence["page"]):
        return ""
    start, end = citation["line_start"], citation["line_end"]
    if start < 1 or end < start:
        return ""
    lines = page_lines(citation.get("quote", ""))
    left, right = max(start, evidence["line_start"]), min(end, evidence["line_end"])
    return normalize("\n".join(lines[left - start:right - start + 1])) if left <= right else ""


def calculate(calc: dict) -> Decimal:
    left, right = calc["operands"]
    a, b = Decimal(left["value"]), Decimal(right["value"])
    op = calc["operation"]
    if op == "difference" and left["unit"] == right["unit"]:
        return a - b
    if op == "growth_pct" and left["unit"] == right["unit"] and b:
        return (a - b) * 100 / b
    if op == "margin_pct" and left["unit"] == right["unit"] and a:
        return (a - b) * 100 / a
    if op == "ratio_pct" and left["unit"] == right["unit"] and b:
        return a * 100 / b
    if op == "percentage" and right["unit"] == "%":
        return a * b / 100
    if op == "increase" and right["unit"] == "%":
        return a * (1 + b / 100)
    raise ValueError("invalid operation, operand units or zero denominator")


def _has_unit_header(lines: list[str], unit: str) -> bool:
    unit = normalize(unit)
    for h in lines:
        nh = normalize(h)
        if nh == unit or re.fullmatch(rf"\((?:人民币?)?{re.escape(unit)}\)", nh) or f"({unit})" in nh:
            return True
        if ("单位" in nh or "币种" in nh or "除非另有" in nh or "另有指明" in nh) and (
            nh.endswith(unit)
            or nh.endswith(unit + ")")
            or re.search(rf"(?:^|[(:：,，\s]|人民币){re.escape(unit)}(?:计)?(?:$|[),，:：\s])", nh) is not None
        ):
            return True
    return False


def check_facts(case: dict, answer: str, citations: list[dict], pages: dict | None) -> list[dict]:
    expected = case.get("expected") or {}
    facts = expected.get("facts") or ([expected] if "value" in expected else [])
    subjects = {normalize(f["subject"]) for f in facts if f.get("subject")}
    gold = case["gold_evidence"]

    def supported(item: dict) -> bool:
        index = item.get("evidence_index", 0)
        if not 0 <= index < len(gold):
            raise ValueError(f"invalid gold evidence index {index}")
        evidence = gold[index]
        for citation in citations:
            text = source_lines(citation, evidence)
            if not text:
                continue
            if contains(text, item):
                return True
            # Bare amounts require an explicit unit in a table or statement header.
            key = (evidence["document_id"], evidence["page"])
            lines = pages.get(key, [])[:evidence["line_end"]] if pages is not None else page_lines(citation["quote"])
            unit = item.get("unit")
            if not unit:
                continue
            if text.startswith("|"):
                headers = next((h for h in reversed(lines) if "|" in h and unit in normalize(h)), "")
                labels = normalize(headers).strip("|").split("|")
                cells = text.strip("|").split("|")
                if any(unit in label and item.get("column", "") in label
                       and contains(cell, item, allow_header=True) for label, cell in zip(labels, cells)):
                    return True
            elif _has_unit_header(lines, unit):
                if contains(text, item, allow_header=True):
                    return True
        return False

    checks = []
    for fact in facts:
        answer_ok = matches_answer(answer, fact, subjects)
        calc = fact.get("calculation")
        if calc:
            unit = "%" if calc["operation"] in {"growth_pct", "margin_pct", "ratio_pct"} else calc["operands"][0]["unit"]
            recomputed = calculate(calc)
            parsed = numeric(fact)
            if parsed is None or parsed[1] != unit:
                raise ValueError("expected result disagrees with the annotated calculation")
            expected_val, _ = parsed
            exp = expected_val.as_tuple().exponent
            scale = Decimal(10) ** (exp if isinstance(exp, int) and exp < 0 else 0)
            if recomputed.quantize(scale, rounding=ROUND_HALF_UP) != expected_val:
                raise ValueError("expected result disagrees with the annotated calculation")
            source_ok = all(supported(item) for item in calc["operands"])
        else:
            source_ok = supported(fact)
        checks.append({
            "name": fact.get("name", str(fact["value"])),
            "answer_match": answer_ok,
            "evidence_match": source_ok,
        })
    return checks

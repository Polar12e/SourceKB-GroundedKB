"""Evidence-based second opinion. The original benchmark remains immutable.

Additional proof paths are reviewed *source coordinates*, never model outputs.
Each path is an AND of operands, alternatives for a fact are OR, and every
requested fact must be supported. This module has no dependency on Agent code.
"""
from __future__ import annotations

import json
import re
from collections import defaultdict
from dataclasses import dataclass
from decimal import Decimal, ROUND_HALF_UP, localcontext
from pathlib import Path

from eval.facts import calculate, matches_answer, normalize, numeric
from eval.fingerprint import sha256_file
from eval.run_answer import score_answer, verified_citations

_SCALE = {"": 1, "千": 1000, "万": 10_000, "百万": 1_000_000, "亿": 100_000_000}
_UNITS = {prefix + base: (scale, base) for prefix, scale in _SCALE.items()
          for base in ("元", "美元", "港元", "人", "辆", "片", "台")}
_UNITS.update({"%": (1, "%"), "个百分点": (1, "个百分点")})
_NUMBER = re.compile(r"(?<![\d.])[+-]?\d+(?:\.\d+)?(?![\d.])")
_AMOUNT = re.compile(r"(?<![\d.+-])([+-]?\d+(?:\.\d+)?)(" +
                     "|".join(sorted(_UNITS, key=len, reverse=True)) + r")")
_EQUATION = re.compile(r"(?<![\d.+*/×÷^-])(\d+(?:\.\d+)?)([+-])(\d+(?:\.\d+)?)=(-?\d+(?:\.\d+)?)(?![\d.+*/×÷%^-])")
_YEAR = re.compile(r"(?:19|20)\d{2}(?=年)")
_QUARTER = re.compile(r"第[一二三四]季|上半年|下半年")
_ALIASES = {
    "归属于母公司股东的净利润": "归母净利润",
    "归属于母公司所有者的净利润": "归母净利润",
    "经营活动产生的现金流量净额": "经营现金流净额",
    "研究开发人员": "研发人员",
    "研究与开发人员": "研发人员",
    "本期营业收入": "营业收入",
    "负债合计": "总负债",
    "资产总计": "总资产",
}


def canonical(text: str) -> str:
    text = normalize(text)
    for old, new in _ALIASES.items():
        text = text.replace(old, new)
    return text


def convert(value: Decimal, unit: str, target: str) -> Decimal | None:
    if unit == target:
        return value
    if unit not in _UNITS or target not in _UNITS:
        return None
    scale, kind = _UNITS[unit]
    divisor, destination = _UNITS[target]
    return value * scale / divisor if kind == destination else None


def rounded(value: Decimal, places: int) -> Decimal:
    return value.quantize(Decimal(1).scaleb(-places), rounding=ROUND_HALF_UP)


@dataclass(frozen=True)
class Source:
    doc: str
    page: int
    line: int
    unit: str
    number: int = 1
    header: int | None = None
    wrap: bool = False
    magnitude: bool = False

    def covered(self, citations: list[dict]) -> bool:
        return any(c["document_id"] == self.doc and c["page"] == self.page
                   and c["line_start"] <= self.line and c["line_end"] >= self.line + int(self.wrap)
                   for c in citations)

    def read(self, pages: dict, expected: dict) -> Decimal:
        lines = pages.get((self.doc, self.page), [])
        if self.line < 1 or self.line + int(self.wrap) > len(lines) or self.number < 1:
            raise ValueError(f"invalid source locator: {self}")
        text = normalize(lines[self.line - 1])
        matches = list(_NUMBER.finditer(text))
        if len(matches) < self.number or self.unit not in _UNITS:
            raise ValueError(f"no supported quantity: {self}")
        match = matches[self.number - 1]
        tail = text[match.end():]
        if self.wrap:
            tail += normalize(lines[self.line])
        if self.header is None:
            if not tail.startswith(self.unit):
                raise ValueError(f"inline unit mismatch: {self}")
        else:
            if not 1 <= self.header <= self.line:
                raise ValueError(f"invalid unit header: {self}")
            header = normalize(lines[self.header - 1])
            if not re.search(r"(?<![千万百亿美港])" + re.escape(self.unit), header):
                raise ValueError(f"header unit mismatch: {self}")
        value = Decimal(match[0])
        if text[:match.start()].endswith("(") and tail.startswith(")") and not self.magnitude:
            value = -value
        gold = numeric(expected)
        if not gold:
            raise ValueError("non-numeric alternative proof")
        original, unit = gold
        scaled = convert(value, self.unit, unit)
        if scaled is None or rounded(scaled, -original.as_tuple().exponent) != original:
            raise ValueError(f"source does not reproduce annotated operand: {self}")
        return scaled


@dataclass(frozen=True)
class Proof:
    sources: tuple[Source, ...]
    result: Decimal


def compile_proofs(rows: list[dict], cases: list[dict], pages: dict,
                   companies: dict[str, str] | None = None) -> dict:
    cases_by_id = {c["case_id"]: c for c in cases}
    compiled = defaultdict(list)
    for row in rows:
        case = cases_by_id.get(row["case"])
        index = row["fact"]
        if not case or not 0 <= index < len(case["expected"]["facts"]):
            raise ValueError(f"unknown case or fact: {row}")
        fact = case["expected"]["facts"][index]
        calc = fact.get("calculation")
        operands = calc["operands"] if calc else [fact]
        sources = tuple(Source(**s) for s in row["sources"])
        if len(sources) != len(operands) or any(s.doc not in {e["document_id"] for e in case["gold_evidence"]}
                                                for s in sources):
            raise ValueError(f"invalid alternative operands: {row}")
        for src, operand in zip(sources, operands, strict=True):
            gold_doc = case["gold_evidence"][operand.get("evidence_index", 0)]["document_id"]
            if src.doc != gold_doc and (not companies or not companies.get(gold_doc)
                                         or companies.get(src.doc) != companies[gold_doc]):
                raise ValueError(f"alternative operand belongs to another issuer: {src}")
        values = [s.read(pages, op) for s, op in zip(sources, operands, strict=True)]
        if calc:
            bound = [dict(op, value=str(v)) for op, v in zip(operands, values, strict=True)]
            result = calculate(dict(calc, operands=bound))
        else:
            result = values[0]
        compiled[row["case"], index].append(Proof(sources, result))
    return compiled


def load_proofs(path: Path, cases_path: Path, corpus: Path, cases: list[dict], pages: dict,
                   companies: dict[str, str] | None = None) -> dict:
    spec = json.loads(path.read_text())
    if (spec.get("version") != 1 or spec["cases_sha256"] != sha256_file(cases_path)
            or spec["corpus_sha256"] != sha256_file(corpus)):
        raise ValueError("proofs require the original dataset and corpus; revalidate coordinates first")
    return compile_proofs(spec["proofs"], cases, pages, companies)


def contradiction(case: dict, text: str, issuers: dict[str, str]) -> str:
    q = normalize(case["question"])
    bounds = r"(?:不到|不足|超过|少于|大于|低于|高于)"
    if re.search(r"(?:不是|并非|不为|不等于|而非|并不等于)(?:人民币|约)?[+-]?\d", text):
        return "negation"
    if any(m[0] not in q for m in re.finditer(bounds + r"(?=(?:人民币|约)?[+-]?\d)", text)):
        return "qualified_value"
    allowed = {issuers.get(e["document_id"]) for e in case["gold_evidence"]}
    if allowed and None not in allowed:
        for name in set(issuers.values()) - allowed:
            if name and name in text and name not in q:
                return "issuer"
    years = set(_YEAR.findall(q))
    mentioned = set(_YEAR.findall(text))
    if years and mentioned and years.isdisjoint(mentioned):
        return "period"
    periods = set(_QUARTER.findall(q))
    spoken = set(_QUARTER.findall(text))
    if periods and spoken and spoken.isdisjoint(periods):
        return "period"
    for a, op, b, result in _EQUATION.findall(text):
        if max(len(a), len(b), len(result)) > 40:
            return "equation"
        lhs = Decimal(a) + Decimal(b) if op == "+" else Decimal(a) - Decimal(b)
        if lhs != Decimal(result):
            return "equation"
    return ""


def bound_match(text: str, fact: dict, subjects: set[str]) -> bool:
    """Allow a repeated heading before a labelled answer, preserving period and list binding."""
    subject = canonical(fact.get("subject", ""))
    item = dict(fact, subject=subject)
    if matches_answer(text, item, subjects):
        return True
    if not subject or item.get("period") or "分别" in text or "|" in text:
        return False
    for clause in re.split(r"[。;\n]", text):
        starts = [m.start() for m in re.finditer(re.escape(subject), clause)]
        for start in starts[1:]:
            if not _AMOUNT.search(clause[:start]) and matches_answer(clause[start:], item, subjects):
                return True
    return False


def amount_match(text: str, fact: dict, subjects: set[str], source: Decimal, *, detail: bool) -> bool:
    parsed = numeric(fact)
    if not parsed or not parsed[1]:
        return False
    value, target = parsed
    for m in _AMOUNT.finditer(text):
        if len(m[1]) > 40:
            continue
        actual = Decimal(m[1])
        converted = convert(source, target, m[2])
        if converted is None:
            continue
        # Never grant unearned precision. Coarser outputs must at least preserve
        # the reference precision after converting back to its unit.
        if converted != actual:
            if not detail or rounded(converted, -actual.as_tuple().exponent) != actual:
                continue
            step = convert(Decimal(1).scaleb(actual.as_tuple().exponent), m[2], target)
            if step > Decimal(1).scaleb(value.as_tuple().exponent):
                continue
        if bound_match(text, dict(fact, value=m[1], unit=m[2]), subjects):
            return True
    return False


def evaluate(case: dict, payload: dict, pages: dict, proofs: dict, issuers: dict) -> dict:
    """Score one immutable response twice. Record the reason for each change."""
    if not pages:
        raise ValueError("proof scoring requires source pages")
    strict = score_answer(case, payload, 0, pages=pages)
    result = {"case_id": case["case_id"], "strict": strict["status"], "status": "fail", "paths": []}
    if case["type"] == "negative":
        return dict(result, status=strict["status"], reason="negative")
    citations = payload.get("citations", [])
    if payload["status"] != "ok" or not citations:
        return dict(result, reason="not_answered")
    if len(verified_citations(citations, case.get("hard_negatives", []), pages)) != len(citations):
        return dict(result, reason="invalid_quote")
    if payload["answer"].startswith(("【LLM 调用未通过校验", "【当前为抽取式基线")):
        return dict(result, reason="extract_only")
    text = canonical(payload["answer"])
    with localcontext() as ctx:
        ctx.prec = 96
        reason = contradiction(case, text, issuers)
        if reason:
            return dict(result, reason=reason)
        expected = case.get("expected", {})
        facts = expected.get("facts") or ([expected] if "value" in expected else [])
        subjects = {canonical(f["subject"]) for f in facts if f.get("subject")}
        if not facts:
            return dict(result, reason="unlabelled")
        for idx, (fact, check) in enumerate(zip(facts, strict["facts"], strict=True)):
            path = ""
            if check["evidence_match"]:
                if check["answer_match"]:
                    path = "primary"
                elif bound_match(text, fact, subjects):
                    path = "wording"
                elif numeric(fact) and amount_match(text, fact, subjects, numeric(fact)[0], detail=False):
                    path = "unit"
            for proof in proofs.get((case["case_id"], idx), []):
                if not path and all(s.covered(citations) for s in proof.sources):
                    if amount_match(text, fact, subjects, proof.result, detail=True):
                        path = "alternative:" + "+".join(f"{s.doc}/{s.page}/{s.line}" for s in proof.sources)
            result["paths"].append(path or "missing")
    if "missing" in result["paths"]:
        return dict(result, reason="unproven_fact")
    return dict(result, status="pass", reason="complete_proof")


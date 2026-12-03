"""Parser-stage format normalization and origin-coordinate extraction."""

from __future__ import annotations

import math
import re
from typing import Iterable

import pymupdf

_ZERO_WIDTH_PATTERN = re.compile(r"[\u200b\u200c\u200d\ufeff\u00ad]")
_CONTROL_PATTERN = re.compile(r"[\x00-\x08\x0b\x0c\x0e-\x1f\x7f]")
_HEADING_PATTERN = re.compile(r"^(?:#{1,6}\s+|第[一二三四五六七八九十百千0-9]+[章篇节条款])")
_EDGE_PAGE_NUMBER_PATTERN = re.compile(
    r"^(?:[-—–]\s*\d+\s*[-—–]|第\s*\d+\s*页(?:\s*/\s*共\s*\d+\s*页)?|page\s+\d+(?:\s+of\s+\d+)?|\d+\s*/\s*\d+|\d{1,4})$",
    re.IGNORECASE,
)


def clean_text_line(line: str) -> str:
    """Strip invisible/control characters while preserving numbers and verbatim text."""

    cleaned = _ZERO_WIDTH_PATTERN.sub("", line)
    cleaned = _CONTROL_PATTERN.sub("", cleaned)
    cleaned = cleaned.replace("\u00a0", " ").replace("\t", " ")
    return cleaned.strip()


def _is_edge_page_number(line: str) -> bool:
    return bool(_EDGE_PAGE_NUMBER_PATTERN.match(line.strip()))


def strip_repeated_edge_lines(pages: list[list[dict]]) -> list[list[dict]]:
    """Drop repeating page headers/footers and isolated edge page numbers across multi-page PDFs."""

    if len(pages) < 2:
        return pages

    top_counts: dict[str, int] = {}
    bottom_counts: dict[str, int] = {}
    for lines in pages:
        if not lines:
            continue
        first = lines[0]["text"]
        last = lines[-1]["text"]
        top_counts[first] = top_counts.get(first, 0) + 1
        if len(lines) > 1:
            bottom_counts[last] = bottom_counts.get(last, 0) + 1

    threshold = max(3, math.ceil(len(pages) * 0.6))
    repeated_tops = {
        text
        for text, count in top_counts.items()
        if count >= threshold and len(text) <= 80 and not _HEADING_PATTERN.match(text)
    }
    repeated_bottoms = {
        text
        for text, count in bottom_counts.items()
        if count >= threshold and len(text) <= 80 and not _HEADING_PATTERN.match(text)
    }

    cleaned_pages: list[list[dict]] = []
    for lines in pages:
        if not lines:
            cleaned_pages.append([])
            continue
        start = 0
        end = len(lines)
        first_text = lines[0]["text"]
        if first_text in repeated_tops or _is_edge_page_number(first_text):
            start = 1
        if end - start >= 1:
            last_text = lines[end - 1]["text"]
            if last_text in repeated_bottoms or _is_edge_page_number(last_text):
                end -= 1
        cleaned_pages.append(lines[start:end])
    return cleaned_pages


def _build_canonical_text_and_anchors(raw_lines: Iterable[dict]) -> tuple[str, list[dict]]:
    """Build canonical page text and 1-based line origin anchors."""

    kept: list[dict] = []
    blank_pending = False
    rendered_parts: list[str] = []
    anchors: list[dict] = []
    cursor = 0
    line_no = 0

    for item in raw_lines:
        text = str(item.get("text", ""))
        if not text:
            if kept:
                blank_pending = True
            continue
        if rendered_parts:
            sep = "\n\n" if blank_pending else "\n"
            rendered_parts.append(sep)
            cursor += len(sep)
        blank_pending = False
        line_no += 1
        char_start = cursor
        char_end = char_start + len(text)
        rendered_parts.append(text)
        cursor = char_end

        anchor: dict[str, object] = {
            "line": line_no,
            "char_start": char_start,
            "char_end": char_end,
        }
        bbox = item.get("bbox")
        if bbox is not None:
            anchor["bbox"] = bbox
        anchors.append(anchor)
        kept.append(item)

    return "".join(rendered_parts), anchors


def _clamp_norm_bbox(bbox: tuple[float, float, float, float], width: float, height: float) -> list[float] | None:
    if width <= 0 or height <= 0:
        return None
    x0, y0, x1, y1 = bbox
    return [
        round(max(0.0, min(1.0, x0 / width)), 4),
        round(max(0.0, min(1.0, y0 / height)), 4),
        round(max(0.0, min(1.0, x1 / width)), 4),
        round(max(0.0, min(1.0, y1 / height)), 4),
    ]


def extract_pdf_pages_with_anchors(data: bytes) -> list[dict]:
    """Extract PDF pages cleanly with normalized per-line bounding boxes."""

    raw_pages: list[list[dict]] = []
    with pymupdf.open(stream=data, filetype="pdf") as document:
        for page in document:
            width = float(page.rect.width or 0.0)
            height = float(page.rect.height or 0.0)
            page_dict = page.get_text("dict")
            page_items: list[dict] = []
            for block in page_dict.get("blocks", []):
                if block.get("type") != 0:
                    continue
                for line in block.get("lines", []):
                    raw_text = "".join(span.get("text", "") for span in line.get("spans", []))
                    cleaned = clean_text_line(raw_text)
                    if not cleaned:
                        continue
                    raw_bbox = line.get("bbox")
                    norm_bbox = (
                        _clamp_norm_bbox(tuple(float(v) for v in raw_bbox), width, height)
                        if raw_bbox and len(raw_bbox) == 4
                        else None
                    )
                    page_items.append({"text": cleaned, "bbox": norm_bbox})
            raw_pages.append(page_items)

    stripped_pages = strip_repeated_edge_lines(raw_pages)
    results: list[dict] = []
    for number, items in enumerate(stripped_pages, start=1):
        text, anchors = _build_canonical_text_and_anchors(items)
        results.append(
            {
                "page": number,
                "text": text,
                "source_anchors": anchors,
            }
        )
    return results


def extract_text_pages_with_anchors(text: str, page_break_pattern: re.Pattern[str]) -> list[dict]:
    """Normalize UTF-8 Markdown/plain-text pages and compute 1-based line char offsets."""

    normalized = text.replace("\r\n", "\n").replace("\r", "\n")
    pages: list[dict] = []
    for part in page_break_pattern.split(normalized):
        if not part.strip():
            continue
        raw_lines = [{"text": clean_text_line(line)} for line in part.splitlines()]
        canonical, anchors = _build_canonical_text_and_anchors(raw_lines)
        if canonical.strip():
            pages.append(
                {
                    "page": len(pages) + 1,
                    "text": canonical,
                    "source_anchors": anchors,
                }
            )
    return pages

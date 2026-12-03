"""Line-aware chunking and tokenization for retrieval.

Ported from the legacy project's ``src/retrieval.py`` with two changes:

- chunks carry a stable ``document_id:p<page>:c<index>`` id;
- positions are expressed as page/line locators instead of a bare page number.

Numbers are normalized (``2,928,031`` -> ``2928031``), Chinese runs are
indexed as character bigrams, and chunks are split on line boundaries with a
character overlap.
"""

from __future__ import annotations

import re
from dataclasses import dataclass
from typing import Iterable, Mapping

from core.text import normalize, page_lines, tokenize

from .documents import DocumentMeta

CHUNK_SIZE = 360
CHUNK_OVERLAP = 80
POLICY_CATEGORIES = frozenset({"policy", "governance"})
POLICY_DOC_TYPES = frozenset({"policy", "governance", "charter", "regulation", "handbook"})

_MD_HEADING = re.compile(r"^(#{1,6})\s+(.+?)\s*$")
_CHAPTER_HEADING = re.compile(r"^第[一二三四五六七八九十百千0-9]+[章篇节](?:[\s、:：].*|\s*)$")
_CLAUSE_HEADING = re.compile(r"^第[一二三四五六七八九十百千0-9]+[条款](?:[\s、:：].*|\s*)$")
_TABLE_ROW = re.compile(r"^\|.*\|$")
_FENCE_OPEN = re.compile(r"^(```|~~~)")


@dataclass(frozen=True)
class Page:
    """One page of a source document."""

    document_id: str
    page: int
    text: str


@dataclass(frozen=True)
class Chunk:
    """A line-aware chunk and its stable identity."""

    chunk_id: str
    document_id: str
    page: int
    index: int
    text: str
    line_start: int
    line_end: int
    section: str | None = None
    index_text: str | None = None
    char_start: int = 0
    char_end: int = 0


def line_char_spans(text: str) -> dict[int, tuple[int, int]]:
    """Map 1-based non-empty line numbers (matching ``page_lines``) to char spans in ``text``."""

    spans: dict[int, tuple[int, int]] = {}
    cursor = 0
    line_no = 0
    for raw_line in text.splitlines(keepends=True):
        stripped = raw_line.strip()
        line_len = len(raw_line)
        if stripped:
            line_no += 1
            leading = len(raw_line) - len(raw_line.lstrip())
            start = cursor + leading
            spans[line_no] = (start, start + len(stripped))
        cursor += line_len
    return spans


def _split_protected_units(
    lines: list[str],
    max_atomic_chars: int,
) -> list[tuple[list[tuple[int, str]], bool]]:
    """Group Markdown fenced code blocks and multi-line tables as atomic units."""

    units: list[tuple[list[tuple[int, str]], bool]] = []
    idx = 0
    total = len(lines)
    while idx < total:
        line = lines[idx]
        fence = _FENCE_OPEN.match(line)
        if fence:
            marker = fence.group(1)
            block = [(idx + 1, line)]
            block_len = len(line)
            j = idx + 1
            closed = False
            while j < total and block_len + 1 + len(lines[j]) <= max_atomic_chars:
                block.append((j + 1, lines[j]))
                block_len += 1 + len(lines[j])
                if lines[j].startswith(marker):
                    j += 1
                    closed = True
                    break
                j += 1
            if closed and len(block) >= 2:
                units.append((block, True))
                idx = j
                continue

        if _TABLE_ROW.match(line) and idx + 1 < total and _TABLE_ROW.match(lines[idx + 1]):
            block = [(idx + 1, line)]
            block_len = len(line)
            j = idx + 1
            while j < total and _TABLE_ROW.match(lines[j]) and block_len + 1 + len(lines[j]) <= max_atomic_chars:
                block.append((j + 1, lines[j]))
                block_len += 1 + len(lines[j])
                j += 1
            units.append((block, True))
            idx = j
            continue

        units.append(([(idx + 1, line)], False))
        idx += 1
    return units


def chunk_page_spans(
    text: str,
    size: int = CHUNK_SIZE,
    overlap: int = CHUNK_OVERLAP,
) -> list[tuple[str, int, int]]:
    """Split a page into line-aware ``(text, line_start, line_end)`` chunks."""

    lines = page_lines(text)
    if not lines:
        return []
    max_atomic = max(size * 4, 1600)
    units = _split_protected_units(lines, max_atomic)
    chunks: list[tuple[str, int, int]] = []
    current: list[tuple[int, str]] = []
    length = 0
    prev_protected = False

    for block, is_protected in units:
        block_len = sum(len(item[1]) for item in block)
        if current and length + block_len > size:
            chunks.append(
                ("\n".join(line_text for _, line_text in current), current[0][0], current[-1][0])
            )
            if is_protected or prev_protected:
                current = []
                length = 0
            else:
                tail: list[tuple[int, str]] = []
                tail_length = 0
                for previous in reversed(current):
                    if tail_length + len(previous[1]) > overlap:
                        break
                    tail.insert(0, previous)
                    tail_length += len(previous[1])
                current = tail
                length = tail_length

        current.extend(block)
        length += block_len
        prev_protected = is_protected

    if current:
        chunks.append(
            ("\n".join(line_text for _, line_text in current), current[0][0], current[-1][0])
        )
    return chunks


def _heading_level_and_title(line: str) -> tuple[int, str, bool] | None:
    """Return ``(level, title, is_clause)`` if ``line`` opens a section or clause."""

    md = _MD_HEADING.match(line)
    if md:
        return len(md.group(1)), md.group(2).strip(), False
    if _CHAPTER_HEADING.match(line):
        level = 2 if "节" in line[:8] else 1
        return level, line.strip(), False
    if _CLAUSE_HEADING.match(line):
        return 3, line.strip(), True
    return None


def chunk_section_spans(
    text: str,
    size: int = CHUNK_SIZE,
    overlap: int = 0,
) -> list[tuple[str, int, int, str | None, str | None]]:
    """Split structured policy/governance text along section and clause boundaries.

    Returns ``(text, line_start, line_end, section, index_text)`` where
    ``text`` stays verbatim for citation grounding and ``index_text`` prepends
    the section breadcrumb only when helpful for retrieval.
    """

    lines = page_lines(text)
    if not lines:
        return []

    units = _split_protected_units(lines, max(size * 4, 1600))
    spans: list[tuple[str, int, int, str | None, str | None]] = []
    heading_stack: list[tuple[int, str]] = []
    current: list[tuple[int, str]] = []
    length = 0
    current_section: str | None = None
    prev_protected = False

    def flush() -> None:
        nonlocal current, length
        if not current:
            return
        piece = "\n".join(item[1] for item in current)
        idx_text = None
        if current_section:
            leaf = current_section.split(" > ")[-1]
            if not piece.startswith(leaf):
                idx_text = f"{current_section}\n{piece}"
            elif " > " in current_section:
                parent_section = current_section.rsplit(" > ", 1)[0]
                if parent_section and parent_section not in piece:
                    idx_text = f"{parent_section}\n{piece}"
        spans.append((piece, current[0][0], current[-1][0], current_section, idx_text))
        current = []
        length = 0

    for block, is_protected in units:
        if not is_protected and len(block) == 1:
            number, line = block[0]
            heading = _heading_level_and_title(line)
            if heading is not None:
                level, title, is_clause = heading
                flush()
                while heading_stack and heading_stack[-1][0] >= level:
                    heading_stack.pop()
                if not is_clause:
                    heading_stack.append((level, title))
                    current_section = " > ".join(item[1] for item in heading_stack) or None
                else:
                    parts = [item[1] for item in heading_stack]
                    clause_prefix = title[:32].strip()
                    if clause_prefix:
                        parts.append(clause_prefix)
                    current_section = " > ".join(parts) or None
                current.append((number, line))
                length = len(line)
                prev_protected = False
                continue

        block_text = "\n".join(item[1] for item in block)
        sep = 1 if current else 0
        if current and length + sep + len(block_text) > size:
            prev_lines = list(current)
            flush()
            if overlap > 0 and not is_protected and not prev_protected:
                tail: list[tuple[int, str]] = []
                tail_len = 0
                for previous in reversed(prev_lines):
                    psep = 1 if tail else 0
                    if tail_len + psep + len(previous[1]) > overlap:
                        break
                    tail.insert(0, previous)
                    tail_len += psep + len(previous[1])
                current = tail
                length = tail_len
                sep = 1 if current else 0
            else:
                sep = 0

        current.extend(block)
        length += sep + len(block_text)
        prev_protected = is_protected

    flush()
    return spans


def make_chunk_id(document_id: str, page: int, index: int) -> str:
    """Stable chunk id shared by indexing, citations and re-indexing."""

    return f"{document_id}:p{page}:c{index}"


def _strategy_for_document(
    document_id: str,
    strategy: str,
    documents: Mapping[str, DocumentMeta] | None,
) -> str:
    if strategy != "auto":
        return strategy
    if documents:
        meta = documents.get(document_id)
        if meta is not None and (
            meta.category in POLICY_CATEGORIES or meta.doc_type in POLICY_DOC_TYPES
        ):
            return "section_clauses"
    return "page_lines"


def chunk_pages(
    pages: Iterable[Page],
    size: int = CHUNK_SIZE,
    overlap: int = CHUNK_OVERLAP,
    *,
    strategy: str = "page_lines",
    documents: Mapping[str, DocumentMeta] | None = None,
) -> list[Chunk]:
    """Chunk pages in deterministic document/page order."""

    chunks: list[Chunk] = []
    for page in sorted(pages, key=lambda item: (item.document_id, item.page)):
        doc_strategy = _strategy_for_document(page.document_id, strategy, documents)
        if doc_strategy == "section_clauses":
            raw_spans = chunk_section_spans(page.text, size=size, overlap=0)
        else:
            raw_spans = [
                (piece, line_start, line_end, None, None)
                for piece, line_start, line_end in chunk_page_spans(
                    page.text, size=size, overlap=overlap
                )
            ]
        char_map = line_char_spans(page.text)
        for index, (piece, line_start, line_end, section, idx_text) in enumerate(raw_spans):
            if piece.strip():
                char_start = char_map.get(line_start, (0, 0))[0]
                char_end = char_map.get(line_end, (0, 0))[1]
                chunks.append(
                    Chunk(
                        chunk_id=make_chunk_id(page.document_id, page.page, index),
                        document_id=page.document_id,
                        page=page.page,
                        index=index,
                        text=piece,
                        line_start=line_start,
                        line_end=line_end,
                        section=section,
                        index_text=idx_text,
                        char_start=char_start,
                        char_end=char_end,
                    )
                )
    return chunks

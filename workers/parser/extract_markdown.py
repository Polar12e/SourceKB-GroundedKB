"""Extract Markdown or plain-text policy/governance documents into GroundedKB JSONL and manifest."""

from __future__ import annotations

import argparse
import re
from pathlib import Path

from .extract_pdf import (
    DOCUMENT_ID_PATTERN,
    PageText,
    sha256_file,
    update_manifest,
    write_pages_jsonl,
)

PAGE_BREAK_PATTERN = re.compile(r"^(?:<!--\s*pagebreak\s*-->|===PAGE===|\f)\s*$", re.MULTILINE)


def extract_markdown_pages(path: Path) -> list[PageText]:
    """Read UTF-8 Markdown/text and split on explicit page markers if present."""

    raw = path.read_text(encoding="utf-8").replace("\r\n", "\n").replace("\r", "\n")
    parts = PAGE_BREAK_PATTERN.split(raw)
    pages: list[PageText] = []
    for part in parts:
        cleaned = part.strip("\n")
        if cleaned.strip():
            pages.append(PageText(page=len(pages) + 1, text=cleaned))
    return pages


def manifest_entry(
    *,
    document_id: str,
    source_path: Path,
    title: str,
    doc_type: str,
    category: str,
    visibility: str,
    lifecycle_status: str,
    pages: list[PageText],
    company: str = "",
    year: int = 0,
    effective_date: str = "",
    language: str = "zh-Hans",
    license_note: str = "internal; not redistributed",
) -> dict[str, object]:
    entry: dict[str, object] = {
        "document_id": document_id,
        "title": title,
        "doc_type": doc_type,
        "category": category,
        "visibility": visibility,
        "lifecycle_status": lifecycle_status,
        "language": language,
        "source_file": source_path.name,
        "sha256": sha256_file(source_path),
        "page_count": len(pages),
        "text_chars": sum(len(page.text) for page in pages),
        "text_quality": "high",
        "license": license_note,
    }
    if company:
        entry["company"] = company
    if year > 0:
        entry["year"] = year
    if effective_date:
        entry["effective_date"] = effective_date
    return entry


def build_argument_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--input", required=True, type=Path)
    parser.add_argument("--document-id", required=True)
    parser.add_argument("--out", required=True, type=Path)
    parser.add_argument("--manifest", type=Path, default=Path("data/manifests/documents.json"))
    parser.add_argument("--title", required=True)
    parser.add_argument("--doc-type", default="policy")
    parser.add_argument("--category", default="policy")
    parser.add_argument("--visibility", choices=("internal", "public_shareholder"), default="internal")
    parser.add_argument("--lifecycle-status", choices=("active", "superseded", "archived"), default="active")
    parser.add_argument("--effective-date", default="")
    parser.add_argument("--company", default="")
    parser.add_argument("--year", type=int, default=0)
    parser.add_argument("--language", default="zh-Hans")
    parser.add_argument("--license", default="internal; not redistributed")
    return parser


def main(argv: list[str] | None = None) -> int:
    args = build_argument_parser().parse_args(argv)
    if not DOCUMENT_ID_PATTERN.fullmatch(args.document_id):
        raise SystemExit(f"invalid document id: {args.document_id}")
    if not args.input.exists():
        raise SystemExit(f"input file not found: {args.input}")

    pages = extract_markdown_pages(args.input)
    if not pages:
        raise SystemExit(f"no content extracted from {args.input}")

    write_pages_jsonl(args.document_id, pages, args.out)
    entry = manifest_entry(
        document_id=args.document_id,
        source_path=args.input,
        title=args.title,
        doc_type=args.doc_type,
        category=args.category,
        visibility=args.visibility,
        lifecycle_status=args.lifecycle_status,
        pages=pages,
        company=args.company,
        year=args.year,
        effective_date=args.effective_date,
        language=args.language,
        license_note=args.license,
    )
    update_manifest(args.manifest, entry)
    print(f"{args.document_id}: {len(pages)} pages, {entry['text_chars']} chars -> {args.out}")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())

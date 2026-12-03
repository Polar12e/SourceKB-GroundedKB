import json

from workers.parser.extract_markdown import extract_markdown_pages, main


def test_extract_markdown_splits_pagebreaks(tmp_path) -> None:
    doc = tmp_path / "policy.md"
    doc.write_text(
        "# 第一章 总则\n第一条 适用全体员工。\n<!-- pagebreak -->\n# 第二章 附则\n第二条 即日起生效。\n",
        encoding="utf-8",
    )

    pages = extract_markdown_pages(doc)

    assert [page.page for page in pages] == [1, 2]
    assert "第一条 适用全体员工。" in pages[0].text
    assert "第二条 即日起生效。" in pages[1].text


def test_extract_markdown_cli_writes_jsonl_and_manifest(tmp_path) -> None:
    doc = tmp_path / "travel.md"
    doc.write_text("# 第一章 总则\n第一条 住宿标准 500 元。\n", encoding="utf-8")
    out = tmp_path / "travel.jsonl"
    manifest = tmp_path / "documents.json"

    exit_code = main(
        [
            "--input",
            str(doc),
            "--document-id",
            "policy-travel-2026",
            "--out",
            str(out),
            "--manifest",
            str(manifest),
            "--title",
            "差旅报销制度 2026",
            "--category",
            "policy",
            "--visibility",
            "internal",
            "--lifecycle-status",
            "active",
            "--effective-date",
            "2026-01-01",
        ]
    )

    assert exit_code == 0
    lines = [json.loads(line) for line in out.read_text(encoding="utf-8").splitlines()]
    assert lines == [
        {
            "document_id": "policy-travel-2026",
            "page": 1,
            "text": "# 第一章 总则\n第一条 住宿标准 500 元。",
        }
    ]
    manifest_rows = json.loads(manifest.read_text(encoding="utf-8"))
    assert len(manifest_rows) == 1
    assert manifest_rows[0]["category"] == "policy"
    assert manifest_rows[0]["visibility"] == "internal"
    assert manifest_rows[0]["lifecycle_status"] == "active"
    assert manifest_rows[0]["effective_date"] == "2026-01-01"

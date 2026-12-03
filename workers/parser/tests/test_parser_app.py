import pymupdf
from fastapi.testclient import TestClient

from workers.parser.app import create_app

client = TestClient(create_app())


def test_parser_healthz() -> None:
    response = client.get("/healthz")
    assert response.status_code == 200
    assert response.json() == {"status": "ok", "service": "parser"}


def test_parse_markdown_policy_extracts_clause_chunks() -> None:
    payload = (
        "# 第一章 总则\u200b\n\n\n\n"
        "第一条 出差住宿上限 500 元。\n\n"
        "| 城市级别 | 住宿限额 |\n"
        "| --- | --- |\n"
        "| 一线城市 | 650 元 |\n"
        "| 二线城市 | 480 元 |\n"
        "<!-- pagebreak -->\n"
        "第二条 需 15 日内报销。\n"
    )
    response = client.post(
        "/parse",
        files={"file": ("travel.md", payload.encode("utf-8"), "text/markdown")},
        data={"document_id": "policy-1", "category": "policy", "doc_type": "policy"},
    )
    assert response.status_code == 200
    body = response.json()
    assert body["page_count"] == 2
    assert len(body["pages"]) == 2
    assert "\u200b" not in body["pages"][0]["text"]
    assert body["pages"][0]["source_anchors"]
    assert body["chunks"][0]["char_end"] > body["chunks"][0]["char_start"] or body["chunks"][0]["char_start"] == 0
    assert any("第一章 总则" in chunk["section"] for chunk in body["chunks"])
    assert any("| 一线城市 | 650 元 |" in chunk["text"] and "| 二线城市 | 480 元 |" in chunk["text"] for chunk in body["chunks"])


def test_parse_pdf_bytes_with_anchors_and_header_cleaning() -> None:
    document = pymupdf.open()
    for page_no in (1, 2, 3):
        page = document.new_page()
        page.insert_text((72, 40), "INTERNAL CONFIDENTIAL HEADER")
        page.insert_text((72, 120), f"Section {page_no} budget limit 120,000 RMB.")
        page.insert_text((280, 760), f"- {page_no} -")
    raw_pdf = document.tobytes()
    document.close()

    response = client.post(
        "/parse",
        files={"file": ("report.pdf", raw_pdf, "application/pdf")},
        data={"document_id": "doc-pdf-1", "doc_type": "annual_report"},
    )
    assert response.status_code == 200
    body = response.json()
    assert body["page_count"] == 3
    first_page = body["pages"][0]
    assert "Section 1 budget limit 120,000 RMB." in first_page["text"]
    assert "INTERNAL CONFIDENTIAL HEADER" not in first_page["text"]
    assert "- 1 -" not in first_page["text"]
    assert first_page["source_anchors"][0]["bbox"]
    assert len(first_page["source_anchors"][0]["bbox"]) == 4
    assert body["chunks"][0]["bboxes"]


def test_parse_rejects_unsupported_extension() -> None:
    response = client.post(
        "/parse",
        files={"file": ("evil.exe", b"mz", "application/octet-stream")},
        data={"document_id": "bad-1"},
    )
    assert response.status_code == 400
    assert response.json()["error"]["code"] == "invalid_request"

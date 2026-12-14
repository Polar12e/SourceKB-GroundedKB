#!/usr/bin/env python3
"""Pretty-print GroundedKB /ask or /search responses in the terminal."""

from __future__ import annotations

import argparse
import json
import os
import sys
import time
import urllib.error
import urllib.request


def parse_filters(items: list[str]) -> dict[str, str]:
    filters: dict[str, str] = {}
    for item in items:
        if "=" not in item:
            raise ValueError(f"invalid filter {item!r}; expected key=value")
        key, value = item.split("=", 1)
        key = key.strip()
        value = value.strip()
        if not key or not value:
            raise ValueError(f"invalid filter {item!r}; key and value must be non-empty")
        filters[key] = value
    return filters


def post_json(url: str, payload: dict, token: str | None) -> tuple[int, dict]:
    headers = {"Content-Type": "application/json"}
    if token:
        headers["Authorization"] = f"Bearer {token}"
    req = urllib.request.Request(
        url,
        data=json.dumps(payload, ensure_ascii=False).encode("utf-8"),
        headers=headers,
        method="POST",
    )
    try:
        with urllib.request.urlopen(req, timeout=90) as resp:
            return resp.status, json.loads(resp.read().decode("utf-8"))
    except urllib.error.HTTPError as exc:
        raw = exc.read().decode("utf-8", errors="replace")
        try:
            data = json.loads(raw)
        except json.JSONDecodeError:
            data = {"error": {"code": f"http_{exc.code}", "message": raw}}
        return exc.code, data


def print_ask(data: dict, elapsed_ms: float) -> None:
    print(f"状态: {data.get('status')} | 耗时: {elapsed_ms:.0f}ms | trace_id: {data.get('trace_id', '-')}")
    print("=" * 72)
    print(data.get("answer", "").strip())
    citations = data.get("citations") or []
    print("-" * 72)
    print(f"引用 ({len(citations)} 条):")
    for idx, cit in enumerate(citations, start=1):
        doc_id = cit.get("document_id", "-")
        page = cit.get("page", "?")
        ls = cit.get("line_start", "?")
        le = cit.get("line_end", "?")
        url = cit.get("url", "")
        print(f"  [{idx}] {doc_id}  p.{page} L{ls}-L{le}")
        if url:
            print(f"      链接: {url}")
        quote_lines = [line.strip() for line in str(cit.get("quote", "")).splitlines() if line.strip()]
        preview = " / ".join(quote_lines[:3])
        if len(quote_lines) > 3:
            preview += f" ... (+{len(quote_lines) - 3} 行)"
        print(f"      原文: {preview}")


def print_search(data: dict, elapsed_ms: float) -> None:
    hits = data.get("hits") or []
    print(f"命中: {len(hits)} 条 | 耗时: {elapsed_ms:.0f}ms")
    print("=" * 72)
    for idx, hit in enumerate(hits, start=1):
        loc = hit.get("locator") or {}
        anc = hit.get("anchor") or {}
        channels = ",".join(hit.get("channels") or [])
        print(
            f"[{idx}] {hit.get('chunk_id')}  score={hit.get('score', 0):.4f}  "
            f"channels=[{channels}]  p.{loc.get('page')} L{anc.get('line_start')}-L{anc.get('line_end')}"
        )
        if loc.get("section"):
            print(f"    章节: {loc['section']}")
        lines = [line.strip() for line in str(hit.get("anchor_text") or hit.get("text") or "").splitlines() if line.strip()]
        for line in lines[:4]:
            print(f"    | {line}")
        if len(lines) > 4:
            print(f"    | ... (+{len(lines) - 4} 行)")


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("text", help="Question (default) or search query (with --search)")
    parser.add_argument("--search", action="store_true", help="Call /search instead of /ask")
    parser.add_argument("--gateway", default=os.getenv("GATEWAY_URL", "http://127.0.0.1:8080"))
    parser.add_argument("--top-k", type=int, default=5)
    parser.add_argument("--filter", action="append", default=[], help="Metadata filter key=value (repeatable)")
    parser.add_argument("--token", default=os.getenv("KB_TOKEN", ""), help="Optional Bearer token")
    args = parser.parse_args(argv)

    try:
        filters = parse_filters(args.filter)
    except ValueError as exc:
        print(f"参数错误: {exc}", file=sys.stderr)
        return 2

    base = args.gateway.rstrip("/")
    endpoint = f"{base}/search" if args.search else f"{base}/ask"
    payload = (
        {"query": args.text, "filters": filters, "top_k": args.top_k}
        if args.search
        else {"question": args.text, "filters": filters, "top_k": args.top_k}
    )

    started = time.perf_counter()
    status, data = post_json(endpoint, payload, args.token or None)
    elapsed_ms = (time.perf_counter() - started) * 1000.0
    if status != 200:
        err = data.get("error") or {}
        print(f"HTTP {status} ({err.get('code', 'error')}): {err.get('message', data)}", file=sys.stderr)
        return 1

    if args.search:
        print_search(data, elapsed_ms)
    else:
        print_ask(data, elapsed_ms)
    return 0


if __name__ == "__main__":
    raise SystemExit(main())

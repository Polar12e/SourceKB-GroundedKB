"""Authenticate callers of the retrieval HTTP service."""

from __future__ import annotations

import hashlib
import json
import os
import re
from dataclasses import dataclass

from fastapi import HTTPException, Request

from core.retrieval.documents import DEFAULT_KNOWLEDGE_BASE, KNOWLEDGE_BASE_ID
from .filters import matches_filters

DIGEST = re.compile(r"[a-f0-9]{64}")
TOKEN = re.compile(r"[A-Za-z0-9_-]{43,128}")


@dataclass(frozen=True)
class Access:
    knowledge_base_id: str
    write: bool

    def filters(self, requested: dict[str, str]) -> dict[str, str]:
        requested_scope = requested.get("knowledge_base_id", "").strip()
        if requested_scope and requested_scope != self.knowledge_base_id:
            raise HTTPException(403, "the requested knowledge base is outside the token scope")
        return {**requested, "knowledge_base_id": self.knowledge_base_id}

    def can_read(self, document_id: str, documents: dict) -> bool:
        return matches_filters(document_id, documents, {"knowledge_base_id": self.knowledge_base_id})


class AccessPolicy:
    def __init__(self) -> None:
        raw = os.getenv("KB_ACCESS_TOKENS", "").strip()
        self.grants: dict[str, Access] = {}
        if not raw:
            return
        try:
            entries = json.loads(raw)
        except ValueError:
            raise ValueError("KB_ACCESS_TOKENS must contain a JSON object of token digests and grants") from None
        if not isinstance(entries, dict) or not entries:
            raise ValueError("KB_ACCESS_TOKENS must contain a JSON object of token digests and grants")
        for digest, grant in entries.items():
            if not DIGEST.fullmatch(digest) or not isinstance(grant, dict):
                raise ValueError("KB_ACCESS_TOKENS contains an invalid token digest or grant")
            scope = grant.get("knowledge_base_id")
            write = grant.get("write", False)
            if (not isinstance(scope, str) or not KNOWLEDGE_BASE_ID.fullmatch(scope)
                    or not isinstance(write, bool) or set(grant) - {"knowledge_base_id", "write"}):
                raise ValueError("KB_ACCESS_TOKENS contains an invalid knowledge base grant")
            self.grants[digest] = Access(scope, write)

    def authorize(self, request: Request, *, write: bool = False) -> Access:
        if not self.grants:
            return Access(DEFAULT_KNOWLEDGE_BASE, True)

        headers = request.headers.getlist("Authorization")
        if len(headers) == 1:
            scheme, _, token = headers[0].partition(" ")
            if scheme.lower() == "bearer" and TOKEN.fullmatch(token):
                grant = self.grants.get(hashlib.sha256(token.encode("ascii")).hexdigest())
                if grant:
                    if write and not grant.write:
                        raise HTTPException(403, "the knowledge base token is read-only")
                    return grant
        raise HTTPException(401, "a valid knowledge base token is required", headers={"WWW-Authenticate": "Bearer"})

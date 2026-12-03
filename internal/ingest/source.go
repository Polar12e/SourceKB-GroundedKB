package ingest

import (
	"fmt"
	"html/template"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"grounded-kb.local/internal/store"
)

// WithAllowedFileRoots appends extra read-only directories from which /documents/{id}/file may serve sources.
func (h *Handler) WithAllowedFileRoots(roots ...string) *Handler {
	for _, root := range roots {
		trimmed := strings.TrimSpace(root)
		if trimmed == "" {
			continue
		}
		if resolved := resolveCleanPath(trimmed); resolved != "" {
			h.allowedRoots = append(h.allowedRoots, resolved)
		}
	}
	return h
}

func (h *Handler) handleGetDocumentFile(w http.ResponseWriter, r *http.Request) {
	ensureRequestID(w, r)
	documentID := strings.TrimSpace(r.PathValue("document_id"))
	if !documentIDRegexp.MatchString(documentID) {
		writeError(w, http.StatusBadRequest, "invalid_request", "invalid document_id")
		return
	}
	doc, sourceFile, found, err := h.store.GetDocumentFile(r.Context(), documentID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "store_error", "failed to inspect document source")
		return
	}
	if !found || doc == nil {
		writeError(w, http.StatusNotFound, "not_found", fmt.Sprintf("document %q not found", documentID))
		return
	}

	resolved := h.resolveAllowedFile(sourceFile)
	if resolved != "" {
		f, err := os.Open(resolved)
		if err == nil {
			defer f.Close()
			if info, statErr := f.Stat(); statErr == nil && info.Mode().IsRegular() {
				ctype := contentTypeForExt(filepath.Ext(resolved))
				w.Header().Set("Content-Type", ctype)
				w.Header().Set("X-Content-Type-Options", "nosniff")
				disp := mime.FormatMediaType("inline", map[string]string{"filename": filepath.Base(resolved)})
				if disp != "" {
					w.Header().Set("Content-Disposition", disp)
				}
				http.ServeContent(w, r, filepath.Base(resolved), info.ModTime(), f)
				return
			}
		}
	}

	if doc.SourceURL != "" {
		http.Redirect(w, r, doc.SourceURL, http.StatusFound)
		return
	}
	writeError(w, http.StatusNotFound, "not_found", fmt.Sprintf("source file unavailable for document %q", documentID))
}

func (h *Handler) handleViewDocumentPage(w http.ResponseWriter, r *http.Request) {
	ensureRequestID(w, r)
	documentID := strings.TrimSpace(r.PathValue("document_id"))
	if !documentIDRegexp.MatchString(documentID) {
		writeError(w, http.StatusBadRequest, "invalid_request", "invalid document_id")
		return
	}

	pageNo := 1
	if rawPage := strings.TrimSpace(r.URL.Query().Get("page")); rawPage != "" {
		parsed, err := strconv.Atoi(rawPage)
		if err != nil || parsed < 1 {
			writeError(w, http.StatusBadRequest, "invalid_request", "page must be >= 1")
			return
		}
		pageNo = parsed
	}
	lineStart := 0
	if rawStart := strings.TrimSpace(r.URL.Query().Get("line_start")); rawStart != "" {
		parsed, err := strconv.Atoi(rawStart)
		if err != nil || parsed < 1 {
			writeError(w, http.StatusBadRequest, "invalid_request", "line_start must be >= 1")
			return
		}
		lineStart = parsed
	}
	lineEnd := lineStart
	if rawEnd := strings.TrimSpace(r.URL.Query().Get("line_end")); rawEnd != "" {
		parsed, err := strconv.Atoi(rawEnd)
		if err != nil || parsed < 1 {
			writeError(w, http.StatusBadRequest, "invalid_request", "line_end must be >= 1")
			return
		}
		lineEnd = parsed
	}
	if lineStart > 0 && lineEnd < lineStart {
		lineEnd = lineStart
	}

	doc, found, err := h.store.GetDocument(r.Context(), documentID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "store_error", "failed to load document")
		return
	}
	if !found || doc == nil {
		writeError(w, http.StatusNotFound, "not_found", fmt.Sprintf("document %q not found", documentID))
		return
	}

	pageRec, pageFound, err := h.store.GetDocumentPage(r.Context(), documentID, pageNo)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "store_error", "failed to load document page")
		return
	}
	if !pageFound || pageRec == nil {
		writeError(w, http.StatusNotFound, "not_found", fmt.Sprintf("page %d not found for document %q", pageNo, documentID))
		return
	}

	anchorByLine := make(map[int]store.SourceAnchor, len(pageRec.SourceAnchors))
	for _, a := range pageRec.SourceAnchors {
		anchorByLine[a.Line] = a
	}

	rawLines := splitPageLines(pageRec.Text)
	type viewLine struct {
		Number      int
		Text        string
		Highlighted bool
		AnchorMeta  string
	}
	lines := make([]viewLine, 0, len(rawLines))
	for idx, text := range rawLines {
		n := idx + 1
		meta := ""
		if a, ok := anchorByLine[n]; ok {
			meta = fmt.Sprintf("char %d-%d", a.CharStart, a.CharEnd)
			if len(a.BBox) == 4 {
				meta += fmt.Sprintf(" | bbox %.2f,%.2f,%.2f,%.2f", a.BBox[0], a.BBox[1], a.BBox[2], a.BBox[3])
			}
		}
		lines = append(lines, viewLine{
			Number:      n,
			Text:        text,
			Highlighted: lineStart > 0 && n >= lineStart && n <= lineEnd,
			AnchorMeta:  meta,
		})
	}

	shortSHA := doc.SHA256
	if len(shortSHA) > 12 {
		shortSHA = shortSHA[:12]
	}

	fileURL := fmt.Sprintf("/documents/%s/file#page=%d", url.PathEscape(documentID), pageNo)
	var prevURL, nextURL string
	if pageNo > 1 {
		prevURL = fmt.Sprintf("/documents/%s/view?page=%d", url.PathEscape(documentID), pageNo-1)
	}
	if doc.PageCount == 0 || pageNo < doc.PageCount {
		nextURL = fmt.Sprintf("/documents/%s/view?page=%d", url.PathEscape(documentID), pageNo+1)
	}

	data := struct {
		Doc       *store.Document
		ShortSHA  string
		Page      int
		LineStart int
		LineEnd   int
		FileURL   string
		PrevURL   string
		NextURL   string
		Lines     []viewLine
	}{
		Doc:       doc,
		ShortSHA:  shortSHA,
		Page:      pageNo,
		LineStart: lineStart,
		LineEnd:   lineEnd,
		FileURL:   fileURL,
		PrevURL:   prevURL,
		NextURL:   nextURL,
		Lines:     lines,
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	_ = documentViewTmpl.Execute(w, data)
}

func (h *Handler) resolveAllowedFile(candidate string) string {
	trimmed := strings.TrimSpace(candidate)
	if trimmed == "" || len(h.allowedRoots) == 0 {
		return ""
	}
	resolved := resolveCleanPath(trimmed)
	if resolved == "" {
		return ""
	}
	for _, root := range h.allowedRoots {
		rel, err := filepath.Rel(root, resolved)
		if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return resolved
		}
	}
	return ""
}

func resolveCleanPath(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		return ""
	}
	if eval, err := filepath.EvalSymlinks(abs); err == nil {
		return eval
	}
	return filepath.Clean(abs)
}

func contentTypeForExt(ext string) string {
	switch strings.ToLower(ext) {
	case ".pdf":
		return "application/pdf"
	case ".md", ".markdown":
		return "text/markdown; charset=utf-8"
	case ".txt":
		return "text/plain; charset=utf-8"
	default:
		return "application/octet-stream"
	}
}

func splitPageLines(raw string) []string {
	normalized := strings.ReplaceAll(strings.ReplaceAll(raw, "\r\n", "\n"), "\r", "\n")
	var out []string
	for _, line := range strings.Split(normalized, "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

var documentViewTmpl = template.Must(template.New("view").Parse(`<!doctype html>
<html lang="zh-CN">
<head>
  <meta charset="utf-8" />
  <meta name="viewport" content="width=device-width, initial-scale=1" />
  <title>{{.Doc.Title}} - 第 {{.Page}} 页 | GroundedKB</title>
  <style>
    body { font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", sans-serif; margin: 0; background: #f7f8fa; color: #1f2328; }
    .topbar { background: #fff; border-bottom: 1px solid #d0d7de; padding: 14px 24px; display: flex; flex-wrap: wrap; gap: 12px; align-items: center; justify-content: space-between; }
    .title { font-size: 16px; font-weight: 600; margin: 0 0 4px 0; }
    .meta { font-size: 12px; color: #57606a; display: flex; flex-wrap: wrap; gap: 8px; }
    .badge { background: #eff2f5; border: 1px solid #d0d7de; border-radius: 999px; padding: 2px 8px; }
    .actions { display: flex; gap: 8px; flex-wrap: wrap; }
    .btn { text-decoration: none; font-size: 13px; padding: 6px 12px; border-radius: 6px; border: 1px solid #d0d7de; background: #fff; color: #0969da; }
    .btn-primary { background: #0969da; border-color: #0969da; color: #fff; }
    .container { max-width: 980px; margin: 20px auto; background: #fff; border: 1px solid #d0d7de; border-radius: 8px; overflow: hidden; }
    .line { display: grid; grid-template-columns: 56px 1fr auto; gap: 12px; padding: 6px 16px; border-bottom: 1px solid #f0f2f4; font-size: 14px; line-height: 1.6; }
    .line:last-child { border-bottom: none; }
    .line.hl { background: #fff8c5; border-left: 4px solid #d4a72c; padding-left: 12px; }
    .num { color: #6e7781; font-family: ui-monospace, SFMono-Regular, Menlo, monospace; font-size: 12px; user-select: none; text-align: right; }
    .txt { white-space: pre-wrap; word-break: break-word; }
    .anchor { color: #8c959f; font-family: ui-monospace, SFMono-Regular, Menlo, monospace; font-size: 11px; align-self: center; }
  </style>
</head>
<body>
  <header class="topbar">
    <div>
      <h1 class="title">{{.Doc.Title}}</h1>
      <div class="meta">
        <span class="badge">{{.Doc.DocumentID}}</span>
        <span class="badge">第 {{.Page}} / {{.Doc.PageCount}} 页</span>
        {{if .Doc.Category}}<span class="badge">{{.Doc.Category}}</span>{{end}}
        {{if .Doc.Visibility}}<span class="badge">{{.Doc.Visibility}}</span>{{end}}
        {{if .Doc.LifecycleStatus}}<span class="badge">{{.Doc.LifecycleStatus}}</span>{{end}}
        {{if .LineStart}}<span class="badge">引用行 L{{.LineStart}}-L{{.LineEnd}}</span>{{end}}
        {{if .ShortSHA}}<span class="badge">sha256:{{.ShortSHA}}</span>{{end}}
      </div>
    </div>
    <nav class="actions">
      {{if .PrevURL}}<a class="btn" href="{{.PrevURL}}">上一页</a>{{end}}
      {{if .NextURL}}<a class="btn" href="{{.NextURL}}">下一页</a>{{end}}
      <a class="btn btn-primary" href="{{.FileURL}}" target="_blank" rel="noopener">打开原文件 (p.{{.Page}})</a>
      {{if .Doc.SourceURL}}<a class="btn" href="{{.Doc.SourceURL}}" target="_blank" rel="noopener">外部来源链接</a>{{end}}
    </nav>
  </header>
  <main class="container">
    {{range .Lines}}
    <div id="L{{.Number}}" class="line{{if .Highlighted}} hl{{end}}">
      <span class="num">{{.Number}}</span>
      <span class="txt">{{.Text}}</span>
      {{if .AnchorMeta}}<span class="anchor">{{.AnchorMeta}}</span>{{end}}
    </div>
    {{end}}
  </main>
</body>
</html>
`))

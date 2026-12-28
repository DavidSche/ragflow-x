package service

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/ragflow-x/ragflow-x/internal/model"
)

// G2 attachment extraction contract (doc/develop/448 §3.2/§3.3). Only formats
// whose text can be extracted before signing a ticket are accepted; PDF/XLSX/
// PPTX and OCR stay behind the G2 lifecycle gate.
const (
	attachmentExtractionVersion = "g2-extract-v1"
	maxAttachmentExtractedRunes = 200_000
	// maxAttachmentDocxXMLBytes bounds the decompressed word/document.xml so a
	// compressed DOCX cannot expand without limit; exceeding it is too_large.
	maxAttachmentDocxXMLBytes = 32 << 20
)

var allowedAttachmentExts = map[string]bool{
	".txt": true, ".md": true, ".csv": true, ".json": true, ".log": true, ".html": true,
	".htm": true, ".docx": true,
}

type attachmentExtractionResult struct {
	State   string
	Text    string
	Digest  string
	Version string
}

func extractionDigest(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

// analyzeAttachmentText classifies an uploaded attachment into the closed
// extraction states and computes the digest over the exactly-extracted text.
// It never calls the model or the engine.
func analyzeAttachmentText(filename string, content []byte) attachmentExtractionResult {
	ext := strings.ToLower(filepath.Ext(strings.TrimSpace(filename)))
	if !allowedAttachmentExts[ext] {
		return attachmentExtractionResult{State: model.AttachmentExtractionUnsupported, Version: attachmentExtractionVersion}
	}
	if len(content) == 0 {
		return attachmentExtractionResult{State: model.AttachmentExtractionCorrupt, Version: attachmentExtractionVersion}
	}
	var text string
	switch ext {
	case ".txt", ".md", ".csv", ".json", ".log", ".html", ".htm":
		if !utf8.Valid(content) || strings.IndexByte(string(content), 0) >= 0 {
			return attachmentExtractionResult{State: model.AttachmentExtractionCorrupt, Version: attachmentExtractionVersion}
		}
		text = string(content)
	case ".docx":
		var failureState string
		text, failureState = extractDocxText(content)
		if failureState != "" {
			return attachmentExtractionResult{State: failureState, Version: attachmentExtractionVersion}
		}
	}
	if strings.TrimSpace(text) == "" {
		return attachmentExtractionResult{State: model.AttachmentExtractionNoUsableText, Version: attachmentExtractionVersion}
	}
	runes := []rune(text)
	state := model.AttachmentExtractionExtracted
	if len(runes) > maxAttachmentExtractedRunes {
		text = string(runes[:maxAttachmentExtractedRunes]) + "\n[truncated]"
		state = model.AttachmentExtractionPartial
	}
	return attachmentExtractionResult{
		State: state, Text: text, Digest: extractionDigest(text), Version: attachmentExtractionVersion,
	}
}

// extractDocxText returns the stripped document text and, on failure, one of
// the closed extraction states: too_large when the decompressed XML exceeds
// the budget, corrupt when the package is unreadable or lacks the document
// part. A readable but empty document is returned as "" with no failure state
// so the caller classifies it as no_usable_text.
func extractDocxText(content []byte) (string, string) {
	zr, err := zip.NewReader(bytes.NewReader(content), int64(len(content)))
	if err != nil {
		return "", model.AttachmentExtractionCorrupt
	}
	for _, f := range zr.File {
		if !strings.EqualFold(f.Name, "word/document.xml") {
			continue
		}
		if f.UncompressedSize64 > maxAttachmentDocxXMLBytes {
			return "", model.AttachmentExtractionTooLarge
		}
		rc, err := f.Open()
		if err != nil {
			return "", model.AttachmentExtractionCorrupt
		}
		b, readErr := io.ReadAll(io.LimitReader(rc, maxAttachmentDocxXMLBytes+1))
		_ = rc.Close()
		if readErr != nil {
			return "", model.AttachmentExtractionCorrupt
		}
		if len(b) > maxAttachmentDocxXMLBytes {
			return "", model.AttachmentExtractionTooLarge
		}
		return stripDocxXml(string(b)), ""
	}
	return "", model.AttachmentExtractionCorrupt
}

var docxXmlTag = regexp.MustCompile(`<[^>]*>`)

func stripDocxXml(s string) string {
	s = strings.ReplaceAll(s, "</w:p>", "\n")
	s = docxXmlTag.ReplaceAllString(s, "")
	s = strings.ReplaceAll(s, "&amp;", "&")
	s = strings.ReplaceAll(s, "&lt;", "<")
	s = strings.ReplaceAll(s, "&gt;", ">")
	s = strings.ReplaceAll(s, "&quot;", `"`)
	s = strings.ReplaceAll(s, "&#39;", "'")
	return strings.TrimSpace(s)
}

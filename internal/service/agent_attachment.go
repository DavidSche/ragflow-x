package service

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
)

const agentAttachmentTicketTTL = 2 * time.Hour

// agentAttachmentClaims is the signed upload ticket payload (doc/develop/448
// §3.2 G2-01). It is an integrity proof only: every use is checked against the
// authoritative attachment_ticket row, including purpose, app, nonce, digest
// and one-time consumption state.
type agentAttachmentClaims struct {
	TicketID          string `json:"tid,omitempty"`
	Purpose           string `json:"p,omitempty"`
	FileID            string `json:"f"`
	Name              string `json:"n"`
	Size              int64  `json:"s"`
	Extension         string `json:"e,omitempty"`
	MimeType          string `json:"m,omitempty"`
	CreatedBy         string `json:"c"`
	AgentID           string `json:"a,omitempty"`
	ChatID            string `json:"ch,omitempty"`
	TenantID          string `json:"t"`
	UserID            string `json:"u"`
	ContentDigest     string `json:"cd,omitempty"`
	ExtractionDigest  string `json:"ed,omitempty"`
	ExtractionVersion string `json:"ev,omitempty"`
	IssuedAt          int64  `json:"i,omitempty"`
	ExpiresAt         int64  `json:"x"`
}

func (s *Service) signAgentAttachment(claims agentAttachmentClaims) string {
	payload, err := json.Marshal(claims)
	if err != nil {
		return ""
	}
	key := s.EncryptKey
	if len(key) == 0 {
		key = s.HMACKey
	}
	mac := hmac.New(sha256.New, key)
	mac.Write(payload)
	return base64.RawURLEncoding.EncodeToString(payload) + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (s *Service) parseAgentAttachmentTicket(ticket string) (*agentAttachmentClaims, error) {
	parts := strings.SplitN(ticket, ".", 2)
	if len(parts) != 2 {
		return nil, errors.New("malformed attachment ticket")
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return nil, err
	}
	signature, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, err
	}
	key := s.EncryptKey
	if len(key) == 0 {
		key = s.HMACKey
	}
	mac := hmac.New(sha256.New, key)
	mac.Write(payload)
	if !hmac.Equal(signature, mac.Sum(nil)) {
		return nil, errors.New("invalid attachment ticket signature")
	}
	var claims agentAttachmentClaims
	if err := json.Unmarshal(payload, &claims); err != nil {
		return nil, err
	}
	if claims.FileID == "" || claims.CreatedBy == "" || claims.TenantID == "" {
		return nil, errors.New("incomplete attachment ticket")
	}
	return &claims, nil
}

// validateAttachmentTicketClaims checks the signed claims against the durable
// row field by field. A stateless/legacy ticket lacks ticket_id/purpose/digests
// and is rejected here.
func validateAttachmentTicketClaims(claims *agentAttachmentClaims, row *model.AttachmentTicket, now time.Time) error {
	return validateAttachmentTicketClaimsState(claims, row, now, false)
}

func validateAttachmentTicketClaimsState(claims *agentAttachmentClaims, row *model.AttachmentTicket, now time.Time, allowConsumed bool) error {
	if claims == nil || row == nil {
		return errors.New("attachment ticket is missing")
	}
	if !model.IsAttachmentPurpose(claims.Purpose) || claims.TicketID == "" {
		return errors.New("attachment ticket is not a G2 state-machine ticket")
	}
	var meta struct {
		Name      string `json:"name"`
		Size      int64  `json:"size"`
		Extension string `json:"extension"`
		MimeType  string `json:"mime_type"`
		CreatedBy string `json:"created_by"`
	}
	if err := json.Unmarshal([]byte(row.FileMetaJSON), &meta); err != nil {
		return errors.New("attachment ticket file metadata is invalid")
	}
	if claims.TicketID != row.TicketID || claims.Purpose != row.Purpose ||
		claims.TenantID != row.TenantID || claims.UserID != row.ActorID ||
		claims.FileID != row.FileID || claims.CreatedBy != meta.CreatedBy ||
		claims.Name != meta.Name || claims.Size != meta.Size ||
		claims.Extension != meta.Extension || claims.MimeType != meta.MimeType ||
		claims.ContentDigest == "" || claims.ContentDigest != row.ContentDigest ||
		claims.ExtractionDigest == "" || claims.ExtractionDigest != row.ExtractionDigest ||
		claims.ExtractionVersion == "" || claims.ExtractionVersion != row.ExtractionVersion {
		return errors.New("attachment ticket claims do not match the server record")
	}
	if claims.Purpose == model.AttachmentPurposeAgent && claims.AgentID != row.AppID {
		return errors.New("attachment ticket is bound to another agent")
	}
	if claims.Purpose == model.AttachmentPurposeChat && claims.ChatID != row.AppID {
		return errors.New("attachment ticket is bound to another chat")
	}
	if claims.ExpiresAt <= now.Unix() || row.ExpiresAt.IsZero() || !row.ExpiresAt.After(now) {
		return errors.New("attachment ticket has expired")
	}
	if claims.IssuedAt <= 0 || row.IssuedAt.IsZero() || claims.IssuedAt != row.IssuedAt.Unix() || claims.ExpiresAt != row.ExpiresAt.Unix() {
		return errors.New("attachment ticket timestamps do not match the server record")
	}
	if row.State != model.AttachmentTicketStateIssued && !(allowConsumed && row.State == model.AttachmentTicketStateConsumed) {
		return errors.New("attachment ticket is not in issued state")
	}
	return nil
}

// attachmentTicketCreatedBy extracts the uploaded file creator stored in FileMetaJSON.
func attachmentTicketCreatedBy(r *model.AttachmentTicket) string {
	var meta map[string]interface{}
	if err := json.Unmarshal([]byte(r.FileMetaJSON), &meta); err != nil {
		return ""
	}
	value, _ := meta["created_by"].(string)
	return value
}

package service

import (
	"bytes"
	"context"
	"unicode/utf8"

	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/pkg/strutil"
	connectorpkg "github.com/ragflow-x/ragflow-x/internal/provider/connector"
)

// Sample bounds. Three is enough to see what a source really contains, and five
// is the ceiling because every entry is a full object download: the endpoint
// exists to answer "is this the right source and the right shape", not to dump a
// bucket through the API.
const (
	connectorSampleDefaultItems = 3
	connectorSampleMaxItems     = 5
	connectorSampleMaxRunes     = 2000
	// connectorSampleHeadBytes bounds the binary sniff. The whole object is never
	// walked to decide what its first two thousand characters are.
	connectorSampleHeadBytes = 64 << 10
)

// Sample omission reasons. They are a closed set so a client can render a
// specific sentence instead of an empty excerpt: an empty block reads as "this
// document is empty", which is a different and wrong claim.
const (
	connectorSampleOmittedBinary = "binary"
	connectorSampleOmittedLarge  = "large"
	connectorSampleOmittedEmpty  = "empty"
)

// ConnectorSampleItem is one source entry read for inspection.
//
// `Error` is per item on purpose: one unreadable object must not turn the whole
// answer into a failure, because the operator's next question ("what about the
// other two?") is answerable while the failure is known.
type ConnectorSampleItem struct {
	Key       string `json:"key"`
	Kind      string `json:"kind,omitempty"`
	Size      int64  `json:"size"`
	Revision  string `json:"revision,omitempty"`
	Text      string `json:"text,omitempty"`
	Truncated bool   `json:"truncated"`
	Omitted   string `json:"omitted,omitempty"`
	Error     string `json:"error,omitempty"`
}

// ConnectorSample is the answer of POST /connectors/{id}/sample. `Read` counts
// objects that were downloaded (an object with no excerpt still counts: see
// `Omitted`), while `Failed` counts the downloads that returned an error — the
// two together are what the panel reports, so "3 条里 1 条没读到" is a fact the
// response states rather than one the client infers.
type ConnectorSample struct {
	Items  []ConnectorSampleItem `json:"items"`
	Read   int                   `json:"read"`
	Failed int                   `json:"failed"`
}

// SampleConnector reads the first few entries of a connector's source and
// returns their content, so an operator can see what a source holds before
// trusting a run's counts (read-only: no document, no cursor, no ledger row).
//
// It follows the same plan a run does — per table for a v2 binding — because the
// entries worth sampling are the entries a run would publish, not whatever a
// single flat listing happened to return.
func (s *Service) SampleConnector(ctx context.Context, scopeAll bool, tenantIDs []string, id string, limit int, actorIDs ...string) (*ConnectorSample, error) {
	if limit <= 0 {
		limit = connectorSampleDefaultItems
	}
	if limit > connectorSampleMaxItems {
		return nil, httperr.BadRequest(40337, "connector sample limit exceeded")
	}
	c, err := s.GetConnectorForScope(ctx, scopeAll, tenantIDs, id, actorIDs...)
	if err != nil {
		return nil, err
	}
	p := s.connectorProviders().New(c.Provider)
	if p == nil {
		return nil, httperr.BadRequest(40333, errConnectorProviderUnsup)
	}
	defer connectorpkg.CloseProvider(p)
	spec, serr := parseConnectorSpec(c.SpecJSON)
	if serr != nil {
		return nil, httperr.BadRequest(40333, errConnectorSpecInvalid+": "+serr.Error())
	}
	cred, cerr := s.connectorCredential(ctx, c)
	if cerr != nil {
		return nil, cerr
	}
	cs, cerr := parseConnSpec(c.Provider, spec)
	if cerr != nil {
		return nil, cerr
	}
	settings, _ := s.connectorSettings()
	maxObjectBytes := int64(settings.MaxObjectMB) << 20
	if maxObjectBytes <= 0 {
		maxObjectBytes = connectorpkg.MaxObjectBytes
	}
	out := &ConnectorSample{Items: make([]ConnectorSampleItem, 0, limit)}
	// `listed` counts tables that answered; `firstErr` keeps the first reason one
	// did not, so "every table failed" can still be reported as the source being
	// unreachable rather than as an empty source. One failing table among several
	// is not that: the others are the answer.
	listed := 0
	var firstErr error
	for _, run := range cs.plan(c.Provider) {
		if len(out.Items) >= limit {
			break
		}
		entries, _, lerr := p.List(ctx, run.Spec, cred, "")
		if lerr != nil {
			if firstErr == nil {
				firstErr = lerr
			}
			continue
		}
		listed++
		for _, e := range entries {
			if len(out.Items) >= limit {
				break
			}
			item := s.connectorSampleItem(ctx, p, spec, cred, e, maxObjectBytes)
			out.Items = append(out.Items, item)
			if item.Error != "" {
				out.Failed++
			} else {
				out.Read++
			}
		}
	}
	if listed == 0 && firstErr != nil {
		return nil, httperr.New(502, 40332, errConnectorUnreachable+": "+firstErr.Error())
	}
	return out, nil
}

// connectorSampleItem downloads one entry and reduces it to a display excerpt.
// The download goes through the provider's own Download, so the bytes shown are
// the bytes a run would upload — a preview that fetched them some other way
// would be describing a document nobody indexes.
func (s *Service) connectorSampleItem(ctx context.Context, p connectorpkg.Provider, spec map[string]any, cred map[string]string, e connectorpkg.Entry, maxObjectBytes int64) ConnectorSampleItem {
	item := ConnectorSampleItem{Key: e.Key, Kind: e.Kind, Size: e.Size, Revision: e.Revision}
	if maxObjectBytes > 0 && e.Size > maxObjectBytes {
		item.Omitted = connectorSampleOmittedLarge
		return item
	}
	content, err := p.Download(ctx, spec, cred, e.Key)
	if err != nil {
		item.Error = strutil.Truncate(err.Error(), 300)
		return item
	}
	if len(content) == 0 {
		item.Omitted = connectorSampleOmittedEmpty
		return item
	}
	text, truncated, ok := connectorSampleText(content)
	if !ok {
		item.Omitted = connectorSampleOmittedBinary
		return item
	}
	item.Text, item.Truncated = text, truncated
	return item
}

// connectorSampleText turns content into at most connectorSampleMaxRunes runes.
// The binary verdict is taken from the head only; `ok=false` means "not text"
// and is reported as an omission, never as an empty excerpt.
func connectorSampleText(content []byte) (string, bool, bool) {
	head := content
	if len(head) > connectorSampleHeadBytes {
		head = head[:connectorSampleHeadBytes]
	}
	if bytes.IndexByte(head, 0) >= 0 || !utf8.Valid(head) {
		return "", false, false
	}
	// Slicing stops on a rune boundary rather than after a whole-content conversion:
	// an excerpt of a big file must not cost a copy (or a rune slice) of all of it.
	n := 0
	for i := 0; i < len(content); {
		if n == connectorSampleMaxRunes {
			return string(content[:i]), true, true
		}
		_, size := utf8.DecodeRune(content[i:])
		i += size
		n++
	}
	return string(content), false, true
}

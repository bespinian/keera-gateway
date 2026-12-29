package gateway

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/bespinian/keera-gateway/internal/policy"
)

const (
	// discoverTimeout bounds one read of a backend's list, which is answered
	// from memory.
	discoverTimeout = 15 * time.Second
	// maxListBytes bounds the list. An entry is a few hundred bytes.
	maxListBytes = 8 << 20
)

// listEntry is one model in a backend's /models. Beside OpenAI's id, it reads
// the fields of OpenRouter's model list, which say what the model can do, and
// the names Keera's own list and vLLM's give some of them.
type listEntry struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	// ContextLength is OpenRouter's, MaxContext Keera's and MaxModelLen
	// vLLM's.
	ContextLength int `json:"context_length"`
	MaxContext    int `json:"max_context_tokens"`
	MaxModelLen   int `json:"max_model_len"`
	// Endpoints are the API paths the model serves, such as
	// /api/v1/embeddings.
	Endpoints    []string `json:"endpoints"`
	Architecture struct {
		InputModalities []string `json:"input_modalities"`
	} `json:"architecture"`
	SupportedParameters []string `json:"supported_parameters"`
	// Capabilities are Keera's, as its own list gives them.
	Capabilities []string `json:"capabilities"`
}

// listed reads what an entry says. A capability Keera does not know is
// dropped, as a list may carry another gateway's.
func (e listEntry) listed() policy.Listed {
	l := policy.Listed{
		ID: strings.TrimSpace(e.ID), DisplayName: strings.TrimSpace(e.Name),
		Description: strings.TrimSpace(e.Description),
		MaxContext:  max(cmp.Or(e.ContextLength, e.MaxContext, e.MaxModelLen), 0),
	}
	if kind, ok := policy.KindOfEndpoints(e.Endpoints); ok {
		l.Kind = kind
	}
	var caps []policy.Capability
	for _, c := range e.Capabilities {
		caps = append(caps, policy.Capability(strings.ToLower(strings.TrimSpace(c))))
	}
	if slices.Contains(e.Architecture.InputModalities, "image") {
		caps = append(caps, policy.CapabilityVision)
	}
	if slices.Contains(e.SupportedParameters, "tools") {
		caps = append(caps, policy.CapabilityTools)
	}
	if slices.Contains(e.SupportedParameters, "reasoning") {
		caps = append(caps, policy.CapabilityReasoning)
	}
	caps = slices.DeleteFunc(caps, func(c policy.Capability) bool { return !c.Valid() })
	slices.Sort(caps)
	l.Capabilities = slices.Compact(caps)
	return l
}

// DiscoverModels reads the models a custom provider's backend lists, with
// the client its models' requests leave through. Its errors name no
// credential: an administrator reads them in the panel.
func (s *Server) DiscoverModels(ctx context.Context, d policy.CustomProvider) ([]policy.Listed, error) {
	ctx, cancel := context.WithTimeout(ctx, discoverTimeout)
	defer cancel()
	url := strings.TrimRight(d.Backend, "/") + "/models"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	setCredential(req.Header, "", d.APIKey)
	resp, err := s.clientFor(d.Limited).Do(req)
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, fmt.Errorf("%s did not answer within %s", url, discoverTimeout)
		}
		return nil, fmt.Errorf("%s could not be reached: %w", url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s answered %s", url, resp.Status)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxListBytes+1))
	switch {
	case err != nil:
		return nil, fmt.Errorf("the answer of %s was cut off", url)
	case len(raw) > maxListBytes:
		return nil, fmt.Errorf("the answer of %s is over %d MB", url, maxListBytes>>20)
	}
	var list struct {
		Data []listEntry `json:"data"`
	}
	if err := json.Unmarshal(raw, &list); err != nil || list.Data == nil {
		return nil, fmt.Errorf("%s did not answer with a model list, as OpenAI's "+
			"/v1/models does", url)
	}
	out := make([]policy.Listed, 0, len(list.Data))
	for _, e := range list.Data {
		// An entry without a name would read as a model gone, and turn it off.
		if strings.TrimSpace(e.ID) == "" {
			return nil, fmt.Errorf("%s listed a model without an id", url)
		}
		out = append(out, e.listed())
	}
	return out, nil
}

// Package research gives sessions the open web through the service: a search
// and a page reader that call a provider's API with the service's own key,
// so no session needs a network path or a credential of its own to read the
// web. Exa is the one provider.
package research

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/turns"
)

const (
	defaultURL = "https://api.exa.ai"
	// DefaultKeyEnv names the variable that holds the Exa API key when the
	// configuration names none.
	DefaultKeyEnv = "EXA_API_KEY"
	timeout       = 45 * time.Second
	maxResults    = 10
	highlight     = 1200
	// PageLimit is the most characters of one page a session is given.
	PageLimit = 60000
)

// Exa searches the web and reads pages through the Exa API.
type Exa struct {
	URL  string
	Key  string
	HTTP *http.Client
}

// New returns the web tools of the provider the configuration names. It
// returns nil for the agent provider, which leaves the web to each agent
// backend's own tools. A provider whose API key variable is unset is an
// error: the service does not fall back to another one.
func New(cfg config.Research, client *http.Client) (turns.Research, error) {
	switch cfg.Provider {
	case config.ResearchAgent:
		return nil, nil
	case config.ResearchExa:
	default:
		return nil, fmt.Errorf("research provider %q is not one this build has", cfg.Provider)
	}
	name := cfg.APIKeyEnv
	if name == "" {
		name = DefaultKeyEnv
	}
	key := os.Getenv(name)
	if key == "" {
		return nil, fmt.Errorf("research.provider is exa and %s, which holds its API key, is not set", name)
	}
	base := strings.TrimRight(cfg.URL, "/")
	if base == "" {
		base = defaultURL
	}
	if client == nil {
		client = http.DefaultClient
	}
	return &Exa{URL: base, Key: key, HTTP: client}, nil
}

type result struct {
	Title         string   `json:"title"`
	URL           string   `json:"url"`
	PublishedDate string   `json:"publishedDate"`
	Text          string   `json:"text"`
	Highlights    []string `json:"highlights"`
}

type reply struct {
	Results  []result `json:"results"`
	Statuses []struct {
		ID     string `json:"id"`
		Status string `json:"status"`
		Error  *struct {
			Tag            string `json:"tag"`
			HTTPStatusCode int    `json:"httpStatusCode"`
		} `json:"error"`
	} `json:"statuses"`
	Error string `json:"error"`
	Tag   string `json:"tag"`
}

func (e *Exa) post(ctx context.Context, path string, body any) (reply, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	data, err := json.Marshal(body)
	if err != nil {
		return reply{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.URL+path, bytes.NewReader(data))
	if err != nil {
		return reply{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-api-key", e.Key)
	resp, err := e.HTTP.Do(req)
	if err != nil {
		return reply{}, fmt.Errorf("the Exa API could not be reached: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return reply{}, err
	}
	var out reply
	decodeErr := json.Unmarshal(raw, &out)
	if resp.StatusCode != http.StatusOK {
		why := out.Error
		if why == "" {
			why = strings.TrimSpace(string(raw[:min(len(raw), 300)]))
		}
		return reply{}, fmt.Errorf("the Exa API answered %d: %s", resp.StatusCode, why)
	}
	if decodeErr != nil {
		return reply{}, fmt.Errorf("the Exa API's answer could not be read: %w", decodeErr)
	}
	return out, nil
}

// Search returns up to results results for query as text, each with its
// title, address, date and the passages that match, and how many it found.
func (e *Exa) Search(ctx context.Context, query string, results int) (string, int, error) {
	if results <= 0 {
		results = 5
	}
	out, err := e.post(ctx, "/search", map[string]any{
		"query": query, "type": "auto", "numResults": min(results, maxResults),
		"contents": map[string]any{"highlights": map[string]any{"maxCharacters": highlight}},
	})
	if err != nil {
		return "", 0, err
	}
	if len(out.Results) == 0 {
		return "The search found nothing.", 0, nil
	}
	var b strings.Builder
	for i, r := range out.Results {
		fmt.Fprintf(&b, "%d. %s\n   %s\n", i+1, strings.TrimSpace(r.Title), r.URL)
		if date, _, _ := strings.Cut(r.PublishedDate, "T"); date != "" {
			fmt.Fprintf(&b, "   Published %s\n", date)
		}
		for _, h := range r.Highlights {
			if h = strings.Join(strings.Fields(h), " "); h != "" {
				fmt.Fprintf(&b, "   > %s\n", h)
			}
		}
		b.WriteString("\n")
	}
	return strings.TrimSpace(b.String()), len(out.Results), nil
}

// Read returns the text of the page at address, cut to PageLimit characters.
func (e *Exa) Read(ctx context.Context, address string) (string, error) {
	u, err := url.Parse(address)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", fmt.Errorf("%q is not an http or https address", address)
	}
	out, err := e.post(ctx, "/contents", map[string]any{"urls": []string{address}, "text": map[string]any{"maxCharacters": PageLimit}})
	if err != nil {
		return "", err
	}
	for _, s := range out.Statuses {
		if s.Status != "success" && s.Error != nil {
			return "", fmt.Errorf("the page could not be read: %s (HTTP %d)", s.Error.Tag, s.Error.HTTPStatusCode)
		}
	}
	if len(out.Results) == 0 || strings.TrimSpace(out.Results[0].Text) == "" {
		return "", fmt.Errorf("the page at %s gave no text", address)
	}
	page := out.Results[0]
	text := fmt.Sprintf("# %s\n%s\n\n%s", strings.TrimSpace(page.Title), page.URL, strings.TrimSpace(page.Text))
	if len([]rune(page.Text)) >= PageLimit {
		text += fmt.Sprintf("\n\n[The page continues. Only its first %d characters are given.]", PageLimit)
	}
	return text, nil
}

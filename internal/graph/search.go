package graph

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Mila/Holmes/internal/store"
)

type dateParts struct {
	Parts [][]int `json:"date-parts"`
}
type crossWork struct {
	DOI       string
	Titles    []string `json:"title"`
	Author    []struct{ Family string }
	Published dateParts
	Updates   []struct {
		Type    string
		Updated dateParts
	} `json:"updated-by"`
}
type alexWork struct {
	ID, DOI, Title string
	Date           string `json:"publication_date"`
	Year           int    `json:"publication_year"`
	Authorships    []struct {
		Author struct {
			Name string `json:"display_name"`
		}
	}
	Retracted bool   `json:"is_retracted"`
	Updated   string `json:"updated_date"`
}

func latest(parts []int) string {
	if len(parts) == 0 || len(parts) > 3 || parts[0] <= 0 {
		return ""
	}
	y, m, d := parts[0], 12, 31
	if len(parts) >= 2 {
		m = parts[1]
		d = time.Date(y, time.Month(m)+1, 0, 0, 0, 0, 0, time.UTC).Day()
	}
	if len(parts) == 3 {
		d = parts[2]
	}
	date := fmt.Sprintf("%04d-%02d-%02d", y, m, d)
	if !valid(date) {
		return ""
	}
	return date
}
func (d dateParts) date() string {
	if len(d.Parts) == 0 {
		return ""
	}
	return latest(d.Parts[0])
}
func isoDate(date string) string {
	var parts []int
	for _, s := range strings.Split(date, "-") {
		n, err := strconv.Atoi(s)
		if err != nil {
			return ""
		}
		parts = append(parts, n)
	}
	return latest(parts)
}

// Only provider payloads are cached. Reapply the temporal filter on every read.
func decodeWorks(raw []byte, provider, asOf string) ([]Node, error) {
	var data struct {
		Message struct{ Items []crossWork }
		Results []alexWork
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		return nil, err
	}
	var hits []Node
	add := func(n Node) {
		if n.ID == "" || n.Title == "" || !valid(n.PubDate) || n.PubDate >= asOf {
			return
		}
		n.Text = n.Title
		n.Provider = provider
		n.Hash = fmt.Sprintf("%x", sha256.Sum256([]byte(n.Title)))
		hits = append(hits, n)
	}
	if provider == "crossref" {
		for _, w := range data.Message.Items {
			if len(w.Titles) == 0 {
				continue
			}
			n := Node{ID: w.DOI, Title: w.Titles[0], PubDate: w.Published.date(), SourceURL: "https://doi.org/" + w.DOI}
			for _, a := range w.Author {
				n.Authors = append(n.Authors, a.Family)
			}
			for _, u := range w.Updates {
				if d := u.Updated.date(); u.Type == "retraction" && d != "" && d < asOf {
					n.Retracted = true
				}
			}
			add(n)
		}
	} else {
		for _, w := range data.Results {
			date := isoDate(w.Date)
			if w.Date == "" {
				date = latest([]int{w.Year})
			}
			id := strings.TrimPrefix(w.DOI, "https://doi.org/")
			if id == "" {
				id = w.ID
			}
			n := Node{ID: id, Title: w.Title, PubDate: date, SourceURL: w.ID}
			for _, a := range w.Authorships {
				n.Authors = append(n.Authors, a.Author.Name)
			}
			// An undated current retraction status cannot be projected into the past.
			if updated := isoDate(strings.Split(w.Updated, "T")[0]); updated != "" && updated < asOf {
				n.Retracted = w.Retracted
			}
			add(n)
		}
	}
	return hits, nil
}

type httpStatusError struct {
	provider   string
	code       int
	retryAfter time.Duration
}

func (e httpStatusError) Error() string {
	return fmt.Sprintf("%s literature request: HTTP %d", e.provider, e.code)
}

func transientProviderErr(ctx context.Context, err error) bool {
	if ctx.Err() != nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return true
	}
	var se httpStatusError
	return errors.As(err, &se) && (se.code == http.StatusTooManyRequests || se.code >= 500 && se.code < 600)
}

// A SearchSession paces live provider calls and isolates outages within one review.
type SearchSession struct {
	g        *Graph
	pace     time.Duration
	mu       sync.Mutex
	failures map[string]int
	next     map[string]time.Time
}

const (
	// Circuit opens at 6 points: 3 consecutive timeouts/5xx (+2 each) or 6 consecutive 429s (+1 each).
	circuitLimit = 6
	defaultPace  = 350 * time.Millisecond
)

func (g *Graph) NewSearchSession() *SearchSession {
	pace := defaultPace
	if g != nil && len(g.providerBase) > 0 {
		pace = 0
	}
	return &SearchSession{g: g, pace: pace, failures: map[string]int{}, next: map[string]time.Time{}}
}

func (s *SearchSession) open(provider string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.failures[provider] >= circuitLimit
}

func (s *SearchSession) waitPace(ctx context.Context, provider string) error {
	s.mu.Lock()
	now := time.Now()
	slot := s.next[provider]
	if slot.Before(now) {
		slot = now
	}
	s.next[provider] = slot.Add(s.pace)
	wait := slot.Sub(now)
	s.mu.Unlock()
	if wait <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// Only live completions affect the streak. In-flight successes cannot reset
// an already-open circuit.
func (s *SearchSession) record(ctx context.Context, provider string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failures[provider] >= circuitLimit {
		return
	}
	if err == nil || !transientProviderErr(ctx, err) {
		if err == nil {
			s.failures[provider] = 0
		}
		return
	}
	var se httpStatusError
	if errors.As(err, &se) && se.code == http.StatusTooManyRequests {
		s.failures[provider]++
		cool := se.retryAfter
		if cool <= 0 && s.pace > 0 {
			cool = 1500 * time.Millisecond
		}
		if until := time.Now().Add(cool); until.After(s.next[provider]) {
			s.next[provider] = until
		}
		return
	}
	s.failures[provider] += 2
}

func (g *Graph) Search(ctx context.Context, date, q string) ([]Node, error) {
	return g.NewSearchSession().Search(ctx, date, q)
}

func (s *SearchSession) Search(ctx context.Context, date, q string) ([]Node, error) {
	g := s.g
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !valid(date) || strings.TrimSpace(q) == "" || len(q) > 1024 {
		return nil, errors.New("invalid literature query")
	}
	var hits []Node
	for _, provider := range []string{"crossref", "openalex"} {
		base := g.providerBase[provider]
		if base == "" {
			base = "https://api." + provider + ".org/works"
		}
		rows, err := s.provider(ctx, provider, base, date, q)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err != nil {
			var status httpStatusError
			if errors.As(err, &status) || transientProviderErr(ctx, err) {
				log.Printf("literature %s query skipped: %v", provider, err)
				continue
			}
			return nil, err
		}
		hits = append(hits, rows...)
	}
	if g.Offline || len(hits) == 0 {
		return append(hits, g.Query(date, q).Nodes...), nil
	}
	return hits, nil
}

func (s *SearchSession) provider(ctx context.Context, name, base, date, q string) ([]Node, error) {
	g := s.g
	params := url.Values{"query.bibliographic": {q}, "rows": {"4"}}
	if name == "openalex" {
		params = url.Values{"search": {q}, "per_page": {"4"}}
	}
	target := base + "?" + params.Encode()
	file := filepath.Join(g.dir, "cache", name, fmt.Sprintf("%x.json", sha256.Sum256([]byte(target))))
	raw, err := os.ReadFile(file)
	if err == nil {
		return decodeWorks(raw, name, date)
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	// Offline runs can replay the original dated metadata without contacting a provider.
	if g.Offline || s.open(name) {
		return nil, nil
	}
	if err := s.waitPace(ctx, name); err != nil {
		return nil, err
	}
	if s.open(name) {
		return nil, nil
	}
	hits, err := fetchWorks(ctx, name, target, date, file)
	if ctx.Err() == nil {
		s.record(ctx, name, err)
	}
	return hits, err
}

func fetchWorks(ctx context.Context, name, target, date, file string) ([]Node, error) {
	deadline, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(deadline, http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	// Keep the cache URL independent of the credentials used on the wire.
	params := req.URL.Query()
	agent := "Holmes/1.0"
	if mail := os.Getenv("HOLMES_LITERATURE_MAILTO"); mail != "" {
		agent += " (mailto:" + mail + ")"
		params.Set("mailto", mail)
	}
	if key := os.Getenv("HOLMES_OPENALEX_API_KEY"); name == "openalex" && key != "" {
		params.Set("api_key", key)
	}
	req.Header.Set("User-Agent", agent)
	req.URL.RawQuery = params.Encode()
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		// Client.Do includes the request URL in errors logged by Search.
		err.(*url.Error).URL = target
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		var ra time.Duration
		if res.StatusCode == http.StatusTooManyRequests {
			if sec, err := strconv.Atoi(strings.TrimSpace(res.Header.Get("Retry-After"))); err == nil && sec > 0 {
				ra = min(time.Duration(sec)*time.Second, 5*time.Second)
			}
		}
		return nil, httpStatusError{provider: name, code: res.StatusCode, retryAfter: ra}
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, 2<<20))
	if err != nil {
		return nil, err
	}
	hits, err := decodeWorks(raw, name, date)
	if err != nil {
		return nil, err
	}
	return hits, store.Write(file, raw)
}

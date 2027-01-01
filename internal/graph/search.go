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
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Mila/M-Croche/internal/store"
)

type dateParts struct {
	Parts [][]int `json:"date-parts"`
}
type crossWork struct {
	DOI, Abstract string
	Titles        []string `json:"title"`
	Author        []struct{ Family string }
	Published     dateParts
	Updates       []struct {
		Type    string
		Updated dateParts
	} `json:"updated-by"`
}
type alexWork struct {
	ID, DOI, Title string
	Abstract       map[string][]int `json:"abstract_inverted_index"`
	Date           string           `json:"publication_date"`
	Year           int              `json:"publication_year"`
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
	var hits []Node
	var malformed []error
	add := func(n Node, summary string) {
		if n.ID == "" || strings.TrimSpace(n.Title) == "" || !valid(n.PubDate) || n.PubDate >= asOf {
			return
		}
		workText(&n, summary)
		n.Provider = provider
		hits = append(hits, n)
	}
	if provider == "arxiv" {
		err := arxivWorks(raw, asOf, add)
		return hits, err
	}
	var data struct {
		alexWork
		Message struct {
			crossWork
			Items []crossWork
		}
		Results []alexWork
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		return nil, err
	}
	if provider == "crossref" {
		if data.Message.DOI != "" {
			data.Message.Items = []crossWork{data.Message.crossWork}
		}
		for _, w := range data.Message.Items {
			if len(w.Titles) == 0 {
				continue
			}
			n := Node{ID: w.DOI, Title: plain(w.Titles[0]), PubDate: w.Published.date(), SourceURL: "https://doi.org/" + w.DOI}
			for _, a := range w.Author {
				n.Authors = append(n.Authors, a.Family)
			}
			for _, u := range w.Updates {
				if d := u.Updated.date(); u.Type == "retraction" && d != "" && d < asOf {
					n.Retracted = true
				}
			}
			add(n, plain(w.Abstract))
		}
	} else {
		if data.ID != "" {
			data.Results = []alexWork{data.alexWork}
		}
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
			summary, err := abstract(w.Abstract)
			if err != nil {
				malformed = append(malformed, fmt.Errorf("work %s: %w", id, err))
				continue
			}
			add(n, summary)
		}
	}
	return hits, errors.Join(malformed...)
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
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE) {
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
	g       *Graph
	pace    time.Duration
	mu      sync.Mutex
	history map[string][]int
	errors  []string
	next    map[string]time.Time
}

const (
	// Over 12 live responses, count a timeout or 5xx twice as heavily as a 429.
	circuitLimit = 6
	defaultPace  = 350 * time.Millisecond
)

func (g *Graph) NewSearchSession() *SearchSession {
	pace := defaultPace
	if g != nil && len(g.providerBase) > 0 {
		pace = 0
	}
	return &SearchSession{g: g, pace: pace, history: map[string][]int{}, next: map[string]time.Time{}}
}

func (s *SearchSession) Errors() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.errors)
}

func (s *SearchSession) open(provider string) bool {
	total := 0
	for _, n := range s.history[provider] {
		total += n
	}
	return total >= circuitLimit
}

// Claim the slot only when ready, so another worker's cooldown takes effect.
func (s *SearchSession) waitPace(ctx context.Context, provider string) (bool, error) {
	for {
		s.mu.Lock()
		if s.open(provider) {
			s.mu.Unlock()
			return false, nil
		}
		wait := time.Until(s.next[provider])
		if wait <= 0 {
			pace := s.pace
			if provider == "arxiv" && pace > 0 {
				pace = 3 * time.Second
			}
			s.next[provider] = time.Now().Add(pace)
			s.mu.Unlock()
			return true, ctx.Err()
		}
		s.mu.Unlock()
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return false, ctx.Err()
		case <-timer.C:
		}
	}
}

func (s *SearchSession) record(ctx context.Context, provider string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		s.errors = append(s.errors, err.Error())
	}
	if s.open(provider) {
		return
	}
	weight := 0
	var status httpStatusError
	if errors.As(err, &status) && status.code == http.StatusTooManyRequests {
		weight = 1
		cool := max(status.retryAfter, 4*s.pace)
		if until := time.Now().Add(cool); until.After(s.next[provider]) {
			s.next[provider] = until
		}
	} else if transientProviderErr(ctx, err) {
		weight = 2
	}
	history := append(s.history[provider], weight)
	s.history[provider] = history[max(0, len(history)-2*circuitLimit):]
	if s.open(provider) {
		log.Printf("literature %s circuit open", provider)
	}
}

var exactDOI = regexp.MustCompile(`(?i)^10\.\d{4,9}/\S+$`)

func retryAfter(value string) time.Duration {
	const limit = 30 * time.Second
	if n, err := strconv.Atoi(strings.TrimSpace(value)); err == nil {
		return time.Duration(min(max(n, 0), 30)) * time.Second
	}
	if date, err := http.ParseTime(value); err == nil {
		return min(limit, max(0, time.Until(date)))
	}
	return 0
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
		if err != nil {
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
	params := url.Values{"query.bibliographic": {q}, "rows": {"4"}}
	if name == "openalex" {
		params = url.Values{"search": {q}, "per_page": {"4"}}
	}
	target := base + "?" + params.Encode()
	if exactDOI.MatchString(q) {
		target = base + "/"
		if name == "openalex" {
			target += "https://doi.org/"
		}
		target += url.PathEscape(q)
	}
	return s.request(ctx, name, target, date)
}

func (s *SearchSession) request(ctx context.Context, name, target, date string) ([]Node, error) {
	g := s.g
	if g.dir == "" && g.Offline {
		return nil, nil
	}
	file := filepath.Join(g.dir, "cache", name, fmt.Sprintf("%x.json", sha256.Sum256([]byte(target))))
	raw, err := os.ReadFile(file)
	miss := errors.Is(err, os.ErrNotExist)
	if miss {
		if g.Offline {
			return nil, nil
		}
		if ready, err := s.waitPace(ctx, name); err != nil || !ready {
			return nil, err
		}
		raw, err = fetchWorks(ctx, name, target)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		s.record(ctx, name, err)
		var status httpStatusError
		if errors.As(err, &status) || transientProviderErr(ctx, err) {
			log.Printf("literature %s query skipped: %v", name, err)
			return nil, nil
		}
	}
	if err != nil {
		return nil, err
	}
	hits, err := decodeWorks(raw, name, date)
	if err != nil {
		// Decoders can return independently valid records from a damaged response.
		note := fmt.Sprintf("%s decode: %v", name, err)
		log.Print(note)
		s.mu.Lock()
		s.errors = append(s.errors, note)
		s.mu.Unlock()
		return hits, nil
	}
	if miss {
		return hits, store.Write(file, raw)
	}
	return hits, nil
}

func fetchWorks(ctx context.Context, name, target string) ([]byte, error) {
	deadline, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(deadline, http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	// Keep the cache URL independent of the credentials used on the wire.
	params := req.URL.Query()
	agent := "M-Croche/1.0"
	if mail := os.Getenv("MCROCHE_LITERATURE_MAILTO"); mail != "" {
		agent += " (mailto:" + mail + ")"
		if name != "arxiv" {
			params.Set("mailto", mail)
		}
	}
	if key := os.Getenv("MCROCHE_OPENALEX_API_KEY"); name == "openalex" && key != "" {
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
			ra = retryAfter(res.Header.Get("Retry-After"))
		}
		return nil, httpStatusError{provider: name, code: res.StatusCode, retryAfter: ra}
	}
	return io.ReadAll(io.LimitReader(res.Body, 2<<20))
}

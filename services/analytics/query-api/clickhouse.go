package queryapi

import (
	"context"
	"encoding/csv"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// NewClickHouseRunner returns a Runner backed by ClickHouse's HTTP interface.
//
// The credentials are held only in this struct: they never reach a statement,
// a log line or an error message.
func NewClickHouseRunner(base, user, password string) Runner {
	return &clickhouseRunner{
		base:     strings.TrimSuffix(base, "/"),
		user:     user,
		password: password,
		client:   &http.Client{Timeout: 20 * time.Second},
	}
}

// clickhouseRunner executes one statement over ClickHouse's HTTP interface.
//
// The statement travels in the body, not the URL: a statement with quotes and
// LIKE is one escaping bug away from a different query when it is URL-encoded.
type clickhouseRunner struct {
	base     string
	user     string
	password string
	client   *http.Client
}

func (r *clickhouseRunner) Query(ctx context.Context, sql string) ([][]string, error) {
	params := url.Values{"user": {r.user}, "password": {r.password}}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost,
		r.base+"/?"+params.Encode(), strings.NewReader(sql+" FORMAT CSV"))
	if err != nil {
		return nil, err
	}
	response, err := r.client.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if response.StatusCode != http.StatusOK {
		// The ClickHouse error text names tables and columns; the handler maps
		// this to a generic 503 rather than echoing it to a client.
		return nil, fmt.Errorf("clickhouse %d: %s", response.StatusCode, truncate(string(body), 300))
	}
	records, err := csv.NewReader(strings.NewReader(string(body))).ReadAll()
	if err != nil {
		return nil, fmt.Errorf("parse clickhouse csv: %w", err)
	}
	return records, nil
}

func truncate(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	return text[:limit]
}

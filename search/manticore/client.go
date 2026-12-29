// Package manticore implements search.Ranker and search.Writer over HTTP.
// Schema installation and embedding generation belong to the application.
package manticore

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/bemulima/codechuman-ai/memory"
	"github.com/bemulima/codechuman-ai/search"
)

var (
	tableName               = regexp.MustCompile("^[a-z][a-z0-9_]{0,62}$")
	_         search.Ranker = (*Client)(nil)
	_         search.Writer = (*Client)(nil)
)

type Client struct {
	base, table string
	dims        int
	http        *http.Client
}

// New accepts HTTPS or an HTTP loopback address. Use a trusted transport
// for authentication. Set dimensions to zero for a text-only table.
func New(endpoint, table string, dimensions int, transport http.RoundTripper) (*Client, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Hostname() == "" || u.User != nil || u.Opaque != "" || (u.Path != "" && u.Path != "/") ||
		strings.ContainsAny(endpoint, "?#") || !tableName.MatchString(table) || dimensions < 0 || dimensions > search.MaxDimensions {
		return nil, search.ErrInvalid
	}
	ip, _ := netip.ParseAddr(u.Hostname())
	if u.Scheme != "https" && !(u.Scheme == "http" && ip.IsLoopback()) {
		return nil, search.ErrInvalid
	}
	client := &http.Client{Timeout: 3 * time.Second, Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return &Client{base: u.Scheme + "://" + u.Host, table: table, dims: dimensions, http: client}, nil
}

// Schema returns a migration for a new real-time table. It executes no SQL.
func (c *Client) Schema() string {
	columns := "slot_id string, rev bigint, ref_tag string, expires_ms bigint, content text indexed"
	if c.dims > 0 {
		columns += fmt.Sprintf(", embedding float_vector knn_type='hnsw' knn_dims='%d' hnsw_similarity='cosine'", c.dims)
	}
	return "CREATE TABLE " + c.table + " (" + columns + ")"
}

type object = map[string]any

func (c *Client) post(ctx context.Context, path string, body object, target any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	body["table"] = c.table
	raw, err := json.Marshal(body)
	if err != nil {
		return search.ErrInvalid
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+path, bytes.NewReader(raw))
	if err != nil {
		return search.ErrInvalid
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return search.ErrUnavailable
	}
	defer res.Body.Close()
	if res.StatusCode >= 500 || res.StatusCode == http.StatusTooManyRequests || res.StatusCode == http.StatusRequestTimeout {
		return search.ErrUnavailable
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return search.ErrResponse
	}
	const max = 256 << 10
	data, err := io.ReadAll(io.LimitReader(res.Body, max+1))
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return search.ErrUnavailable
	}
	// Never include server-supplied errors, query or document data in errors.
	var meta struct {
		Error    json.RawMessage `json:"error"`
		TimedOut bool            `json:"timed_out"`
	}
	if len(data) > max || json.Unmarshal(data, &meta) != nil || len(meta.Error) != 0 {
		return search.ErrResponse
	}
	if meta.TimedOut {
		return search.ErrUnavailable
	}
	if json.Unmarshal(data, target) != nil {
		return search.ErrResponse
	}
	return nil
}

func tag(ref memory.Ref) string { return ref.ID + "/" + strconv.FormatInt(ref.Revision, 10) }

func (c *Client) Put(ctx context.Context, d search.Document) error {
	if c == nil || c.http == nil || !d.Valid() || len(d.Vector) != c.dims {
		return search.ErrInvalid
	}
	doc := object{"slot_id": d.Ref.ID, "rev": d.Ref.Revision, "ref_tag": tag(d.Ref), "expires_ms": d.ExpiresAt.UnixMilli(), "content": d.Text}
	if c.dims > 0 {
		doc["embedding"] = d.Vector
	}
	var reply struct {
		Table  string `json:"table"`
		ID     int64  `json:"id"`
		Result string `json:"result"`
	}
	if err := c.post(ctx, "/replace", object{"id": d.ID, "doc": doc}, &reply); err != nil {
		return err
	}
	if reply.Table != c.table || reply.ID != d.ID || (reply.Result != "created" && reply.Result != "updated") {
		return search.ErrResponse
	}
	return nil
}

func (c *Client) Remove(ctx context.Context, through memory.Ref) error {
	if c == nil || c.http == nil || !through.Valid() {
		return search.ErrInvalid
	}
	filters := []object{
		{"equals": object{"slot_id": through.ID}},
		{"range": object{"rev": object{"lte": through.Revision}}},
	}
	return c.remove(ctx, object{"bool": object{"must": filters}})
}

// PurgeExpired is an explicit maintenance operation on this entire table.
func (c *Client) PurgeExpired(ctx context.Context) error {
	if c == nil || c.http == nil {
		return search.ErrInvalid
	}
	return c.remove(ctx, object{"range": object{"expires_ms": object{"lte": time.Now().UnixMilli()}}})
}

func (c *Client) remove(ctx context.Context, query object) error {
	var reply struct {
		Table   string `json:"table"`
		Deleted *int64 `json:"deleted"`
	}
	if err := c.post(ctx, "/delete", object{"query": query}, &reply); err != nil {
		return err
	}
	if reply.Table != c.table || reply.Deleted == nil || *reply.Deleted < 0 {
		return search.ErrResponse
	}
	return nil
}

func (c *Client) Rank(ctx context.Context, q search.Query, allowed []memory.Ref) ([]memory.Ref, error) {
	if c == nil || c.http == nil || !q.Valid() || (len(q.Vector) > 0 && len(q.Vector) != c.dims) || len(allowed) == 0 || len(allowed) > search.MaxSlots {
		return nil, search.ErrInvalid
	}
	tags := make([]string, 0, len(allowed))
	eligible := make(map[memory.Ref]bool, len(allowed))
	for _, r := range allowed {
		if !r.Valid() || eligible[r] {
			return nil, search.ErrInvalid
		}
		eligible[r] = true
		tags = append(tags, tag(r))
	}
	var must []object
	if q.Text != "" {
		must = append(must, object{"match": object{"content": q.Text}})
	}
	must = append(must, object{"in": object{"ref_tag": tags}}, object{"range": object{"expires_ms": object{"gt": time.Now().UnixMilli()}}})
	req := object{"_source": []string{"slot_id", "rev"}, "limit": q.Limit, "query": object{"bool": object{"must": must}}}
	if len(q.Vector) > 0 {
		req["knn"] = object{"field": "embedding", "query_vector": q.Vector, "k": q.Limit}
		if q.Text != "" {
			req["options"] = object{"fusion_method": "rrf"}
		}
	}
	var reply struct {
		Results struct {
			Hits []struct {
				Source struct {
					ID       string `json:"slot_id"`
					Revision int64  `json:"rev"`
				} `json:"_source"`
			} `json:"hits"`
		} `json:"hits"`
	}
	if err := c.post(ctx, "/search", req, &reply); err != nil {
		return nil, err
	}
	hits := reply.Results.Hits
	if hits == nil || len(hits) > q.Limit {
		return nil, search.ErrResponse
	}
	refs := make([]memory.Ref, 0, len(hits))
	for _, hit := range hits {
		ref := memory.Ref{ID: hit.Source.ID, Revision: hit.Source.Revision}
		if !eligible[ref] {
			return nil, search.ErrResponse
		}
		delete(eligible, ref)
		refs = append(refs, ref)
	}
	return refs, nil
}

// Command codex-freeze-agent freezes the client identity of the codex
// accounts through the console API (docs/PLUGIN-CODEX.md §47.4): every
// account without a User-Agent of its own gets the one it sends now (read
// from the plugin's GET /agent/default), and every account without an
// installation_id gets the one the upstream already receives for it. With
// -rollback it removes the User-Agents it wrote that nobody changed since.
//
// It is a dry run unless -apply is given: each account it would change (or
// changed) is printed as one JSON line. Running it again changes nothing.
//
//	codex-freeze-agent -url https://console.example.com [-ids 1,2] [-rollback] [-apply]
//
// The access key (sak_..., account:read and account:update over the
// accounts, codex:manage) comes from SUB2API_ACCESS_KEY.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/codex"
)

const pluginKey = "codex"

// config is what one run does.
type config struct {
	apply    bool
	rollback bool
	ids      []int64
}

func main() {
	base := flag.String("url", "", "console base URL, e.g. https://console.example.com")
	ids := flag.String("ids", "", "only these account ids (comma-separated); default every codex account")
	var c config
	flag.BoolVar(&c.apply, "apply", false, "write the changes (default: dry run)")
	flag.BoolVar(&c.rollback, "rollback", false, "undo the freeze instead")
	flag.Parse()
	key := os.Getenv("SUB2API_ACCESS_KEY")
	var err error
	if c.ids, err = parseIDs(*ids); err == nil && (*base == "" || key == "") {
		err = errors.New("-url and SUB2API_ACCESS_KEY are required")
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	n, err := run(context.Background(), console{client: http.DefaultClient, base: strings.TrimRight(*base, "/"), key: key}, c, os.Stdout)
	mode := "dry run, nothing written; add -apply to write"
	if c.apply {
		mode = "written"
	}
	fmt.Fprintf(os.Stderr, "%d account(s) to change (%s)\n", n, mode)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func parseIDs(s string) ([]int64, error) {
	var ids []int64
	for f := range strings.SplitSeq(s, ",") {
		if f = strings.TrimSpace(f); f == "" {
			continue
		}
		id, err := strconv.ParseInt(f, 10, 64)
		if err != nil || id <= 0 {
			return nil, fmt.Errorf("bad account id %q", f)
		}
		ids = append(ids, id)
	}
	return ids, nil
}

// change is the output line of one account.
type change struct {
	ID             int64    `json:"id"`
	Name           string   `json:"name"`
	Action         string   `json:"action"`
	Fields         []string `json:"fields"`
	UserAgent      string   `json:"user_agent,omitempty"`
	InstallationID string   `json:"installation_id,omitempty"`
	Applied        bool     `json:"applied"`
}

// account is the part of GET /accounts/:id the freeze reads: the
// credentials come with the sensitive fields masked, and the core restores
// a masked value from the stored one when they are sent back.
type account struct {
	ID          int64          `json:"id"`
	Name        string         `json:"name"`
	PluginKey   string         `json:"plugin_key"`
	Credentials map[string]any `json:"credentials"`
}

// run freezes (or rolls back) the accounts c names, printing one change
// line per account it changes, and returns how many it changes. It stops
// at the first failure; a run again picks up where it stopped.
func run(ctx context.Context, cl console, c config, out io.Writer) (int, error) {
	action, ua := "freeze", ""
	if c.rollback {
		action = "rollback"
	} else {
		var d codex.DefaultAgent
		if _, err := cl.do(ctx, http.MethodGet, "/api/v1/p/"+pluginKey+codex.DefaultAgentPath, nil, &d); err != nil {
			return 0, err
		}
		if ua = d.UserAgent; ua == "" {
			return 0, errors.New("the plugin answered no default User-Agent")
		}
	}
	ids := c.ids
	if len(ids) == 0 {
		var err error
		if ids, err = cl.accountIDs(ctx); err != nil {
			return 0, err
		}
	}
	enc := json.NewEncoder(out)
	n := 0
	for _, id := range ids {
		var a account
		if _, err := cl.do(ctx, http.MethodGet, "/api/v1/accounts/"+strconv.FormatInt(id, 10), nil, &a); err != nil {
			return n, err
		}
		if a.PluginKey != pluginKey {
			continue
		}
		var creds map[string]any
		var fields []string
		if c.rollback {
			creds, fields = codex.UnfreezeAgent(a.Credentials)
		} else {
			creds, fields = codex.FreezeAgent(a.ID, a.Credentials, ua)
		}
		if len(fields) == 0 {
			continue
		}
		n++
		ch := change{ID: a.ID, Name: a.Name, Action: action, Fields: fields}
		ch.UserAgent, _ = creds["user_agent"].(string)
		ch.InstallationID, _ = creds["installation_id"].(string)
		if c.apply {
			if _, err := cl.do(ctx, http.MethodPatch, "/api/v1/accounts/"+strconv.FormatInt(a.ID, 10), map[string]any{"credentials": creds}, nil); err != nil {
				return n, fmt.Errorf("account %d: %w", a.ID, err)
			}
			ch.Applied = true
		}
		if err := enc.Encode(ch); err != nil {
			return n, err
		}
	}
	return n, nil
}

// console calls the console API with an access key.
type console struct {
	client    *http.Client
	base, key string
}

// page is the pagination block of a list answer.
type page struct {
	Total int64 `json:"total"`
}

// do sends one request and decodes the answer's data into out (nil: none);
// a status other than 2xx is an error carrying the answer.
func (c console) do(ctx context.Context, method, path string, in, out any) (page, error) {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return page{}, err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return page{}, err
	}
	req.Header.Set("Authorization", "Bearer "+c.key)
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return page{}, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return page{}, err
	}
	if resp.StatusCode/100 != 2 {
		return page{}, fmt.Errorf("%s %s: %d %s", method, path, resp.StatusCode, bytes.TrimSpace(raw))
	}
	var env struct {
		Data json.RawMessage `json:"data"`
		Page page            `json:"page"`
	}
	if out == nil || len(bytes.TrimSpace(raw)) == 0 {
		return page{}, nil
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return page{}, fmt.Errorf("%s %s: %w", method, path, err)
	}
	// Numbers stay as written (expires_at goes back unchanged).
	dec := json.NewDecoder(bytes.NewReader(env.Data))
	dec.UseNumber()
	if err := dec.Decode(out); err != nil {
		return page{}, fmt.Errorf("%s %s: %w", method, path, err)
	}
	return env.Page, nil
}

// accountIDs lists the ids of every account of the plugin, collected before
// any is changed.
func (c console) accountIDs(ctx context.Context) ([]int64, error) {
	const size = 200
	var ids []int64
	for p := 1; ; p++ {
		q := url.Values{"plugin_key": {pluginKey}, "page": {strconv.Itoa(p)}, "page_size": {strconv.Itoa(size)}}
		var rows []struct {
			ID int64 `json:"id"`
		}
		pg, err := c.do(ctx, http.MethodGet, "/api/v1/accounts?"+q.Encode(), nil, &rows)
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			ids = append(ids, r.ID)
		}
		if len(rows) == 0 || int64(len(ids)) >= pg.Total {
			return ids, nil
		}
	}
}

package systembackuptrial

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// The destination comes only from an operator-mounted file. Never forward
// credentials on redirect or send database errors, user data or file names.
type notificationDelivery struct {
	delivered string
	pending   string
}

type alertNotice struct {
	Event  string   `json:"event"`
	Site   string   `json:"site"`
	Side   string   `json:"side"`
	Issues []string `json:"issues"`
}

func alertMessage(p trialEnvironment, a *backupAlerts, readErr error) alertNotice {
	n := alertNotice{Event: "recovered", Site: p.local().Namespace, Side: p.Side, Issues: []string{}}
	if readErr != nil {
		n.Issues = append(n.Issues, "monitor_unavailable")
	} else if a != nil {
		if a.Failed {
			n.Issues = append(n.Issues, "backup_failed")
		}
		if a.Skipped {
			n.Issues = append(n.Issues, "schedule_skipped")
		}
		if a.OffsiteIssues > 0 {
			n.Issues = append(n.Issues, "offsite_issue")
		}
		if a.Archives > 0 {
			n.Issues = append(n.Issues, "archive_issue")
		}
		if a.Freshness == "overdue" || a.Freshness == "empty" {
			n.Issues = append(n.Issues, "no_recent_backup")
		}
		if a.Storage == "low" {
			n.Issues = append(n.Issues, "low_storage")
		}
		if a.Restore != "" {
			n.Issues = append(n.Issues, "restore_issue")
		}
	}
	if len(n.Issues) > 0 {
		n.Event = "alert"
	}
	return n
}

func (d *notificationDelivery) notify(ctx context.Context, path string, p trialEnvironment, a *backupAlerts, readErr error, transport http.RoundTripper) error {
	if a == nil && readErr == nil {
		return nil
	}
	n := alertMessage(p, a, readErr)
	payload, _ := json.Marshal(n)
	key := sourceMaterialSHA256(payload)
	if key == d.delivered && d.pending == "" || n.Event == "recovered" && d.delivered == "" && d.pending == "" {
		return nil
	}
	d.pending = key
	raw, err := readSetting(path, 8192)
	if err != nil {
		return errConfig
	}
	defer clear(raw)
	var cfg struct {
		URL   string `json:"url"`
		Token string `json:"token,omitempty"`
	}
	if !decodeDeliveryJSON(raw, &cfg) || strings.ContainsAny(cfg.Token, "\r\n") {
		return errConfig
	}
	u, err := url.Parse(cfg.URL)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
		return errConfig
	}
	send, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(send, http.MethodPost, cfg.URL, bytes.NewReader(payload))
	if err != nil {
		return errConfig
	}
	req.Header.Set("Content-Type", "application/json")
	if cfg.Token != "" {
		req.Header.Set("Authorization", "Bearer "+cfg.Token)
	}
	client := http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return errConfig
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 2048))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return errConfig
	}
	d.delivered = key
	d.pending = ""
	return nil
}

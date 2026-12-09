// Package observer polls SAP's health endpoint for the payment observer (3.9).
// SAP 5.0.0 reports checks as {"checks":{name:{"status":..., "streams":[...]}}};
// the exact stream fields are check C6, so unknown fields are ignored and the
// alerts use only status, silence and reconnect counts when present.
package observer

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"aidmedium/stellar-anchor/internal/alert"
)

type stream struct {
	Stopped               bool     `json:"stopped"`
	ThreadTerminated      bool     `json:"thread_terminated"`
	SecondsSinceLastEvent *float64 `json:"seconds_since_last_event"`
	Reconnects            *int     `json:"reconnects"`
}

type check struct {
	Status  string   `json:"status"`
	Streams []stream `json:"streams"`
}

type report struct {
	Checks map[string]check `json:"checks"`
}

// Expecting reports whether an open transaction is waiting on a payment, so
// silence from the observer matters.
type Expecting func(ctx context.Context) bool

type Poller struct {
	url       string
	client    *http.Client
	silence   time.Duration
	expecting Expecting
	alerts    alert.Alerter
	// last alert per problem, so an ongoing problem alerts once an hour
	last       map[string]time.Time
	reconnects map[string]int
	now        func() time.Time
}

func NewPoller(url string, silence time.Duration, expecting Expecting, alerts alert.Alerter) *Poller {
	return &Poller{url: url, client: &http.Client{Timeout: 10 * time.Second}, silence: silence,
		expecting: expecting, alerts: alerts, last: map[string]time.Time{}, reconnects: map[string]int{}, now: time.Now}
}

func (p *Poller) Run(ctx context.Context) {
	for _, problem := range p.problems(ctx) {
		if at, ok := p.last[problem]; ok && p.now().Sub(at) < time.Hour {
			continue
		}
		p.last[problem] = p.now()
		p.alerts.Alert(ctx, "payment observer", problem)
	}
}

func (p *Poller) problems(ctx context.Context) []string {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.url, nil)
	if err != nil {
		return []string{"bad health url: " + err.Error()}
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return []string{"health endpoint unreachable"}
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return []string{fmt.Sprintf("health endpoint returned %d", resp.StatusCode)}
	}
	var r report
	if err := json.Unmarshal(body, &r); err != nil {
		return []string{"health response is not JSON"}
	}
	var out []string
	for name, c := range r.Checks {
		if !strings.Contains(strings.ToLower(name), "observer") {
			continue
		}
		if s := strings.ToLower(c.Status); s != "" && s != "green" && s != "up" {
			out = append(out, name+" status is "+c.Status)
		}
		for i, s := range c.Streams {
			key := fmt.Sprintf("%s#%d", name, i)
			if s.Stopped || s.ThreadTerminated {
				out = append(out, key+" stream stopped")
			}
			if s.Reconnects != nil {
				if prev, ok := p.reconnects[key]; ok && *s.Reconnects > prev {
					out = append(out, fmt.Sprintf("%s reconnected (%d total)", key, *s.Reconnects))
				}
				p.reconnects[key] = *s.Reconnects
			}
			if s.SecondsSinceLastEvent != nil && p.silence > 0 &&
				time.Duration(*s.SecondsSinceLastEvent*float64(time.Second)) > p.silence &&
				p.expecting != nil && p.expecting(ctx) {
				out = append(out, fmt.Sprintf("%s silent for %.0fs while a payment is expected", key, *s.SecondsSinceLastEvent))
			}
		}
	}
	return out
}

package observer

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

type alerts struct{ got []string }

func (a *alerts) Alert(_ context.Context, _, d string) { a.got = append(a.got, d) }

func serve(t *testing.T, body *string, code *int) string {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(*code)
		_, _ = w.Write([]byte(*body))
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func TestObserverHealth(t *testing.T) {
	code := 200
	body := `{"checks":{"stellar_payment_observer":{"status":"GREEN","streams":[{"seconds_since_last_event":10,"reconnects":0}]}}}`
	expecting := false
	a := &alerts{}
	p := NewPoller(serve(t, &body, &code), 5*time.Minute, func(context.Context) bool { return expecting }, a)

	p.Run(context.Background())
	assert.Empty(t, a.got)

	body = `{"checks":{"stellar_payment_observer":{"status":"GREEN","streams":[{"seconds_since_last_event":900,"reconnects":2}]}}}`
	p.Run(context.Background())
	assert.Equal(t, []string{"stellar_payment_observer#0 reconnected (2 total)"}, a.got, "silence alone is fine when nothing is expected")

	expecting = true
	p.Run(context.Background())
	assert.Len(t, a.got, 2)
	assert.Contains(t, a.got[1], "silent for 900s")

	p.Run(context.Background())
	assert.Len(t, a.got, 2, "an ongoing problem alerts once an hour")

	body = `{"checks":{"stellar_payment_observer":{"status":"RED","streams":[{"stopped":true}]}}}`
	p.Run(context.Background())
	assert.Contains(t, a.got, "stellar_payment_observer status is RED")
	assert.Contains(t, a.got, "stellar_payment_observer#0 stream stopped")

	code = 503
	p.Run(context.Background())
	assert.Contains(t, a.got, "health endpoint returned 503")
}

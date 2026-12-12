package main

import (
	"html/template"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestQuit(t *testing.T) {
	a := &app{tmpl: template.Must(template.New("").Funcs(funcs).ParseFS(templateFS, "templates/*.html")), token: "t", quit: make(chan struct{})}
	quit := func(token string) int {
		r := httptest.NewRequest("POST", "/avsluta", strings.NewReader(url.Values{"token": {token}}.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		a.serveQuit(w, r)
		return w.Code
	}
	if code := quit("fel"); code != http.StatusForbidden {
		t.Errorf("wrong token: %d", code)
	}
	select {
	case <-a.quit:
		t.Fatal("stopped on a wrong token")
	default:
	}
	if code := quit("t"); code != http.StatusOK {
		t.Errorf("quit: %d", code)
	}
	select {
	case <-a.quit:
	default:
		t.Error("not stopped")
	}
	quit("t") // a second press must not panic
}

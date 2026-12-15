package main

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
)

func TestDatabaseURLEscapesPassword(t *testing.T) {
	cfg := Config{DBHost: "db.example.com", DBPort: "5432", DBUser: "app", DBPassword: "p@ss:w/rd?#", DBName: "opspulse", DBSSLMode: "require"}
	u, err := url.Parse(cfg.DatabaseURL())
	if err != nil {
		t.Fatalf("DSN does not parse: %v", err)
	}
	if pw, _ := u.User.Password(); pw != cfg.DBPassword {
		t.Errorf("password = %q, want %q", pw, cfg.DBPassword)
	}
	if got := u.Query().Get("sslmode"); got != "require" {
		t.Errorf("sslmode = %q, want require", got)
	}
}

func TestValidateURL(t *testing.T) {
	cases := map[string]bool{
		"https://example.com":        true,
		"http://backend:8080/health": true,
		"ftp://example.com":          false,
		"example.com":                false,
		"https://":                   false,
	}
	for in, wantOK := range cases {
		if err := validateURL(in); (err == nil) != wantOK {
			t.Errorf("validateURL(%q) error = %v, want ok=%v", in, err, wantOK)
		}
	}
}

func TestRequireToken(t *testing.T) {
	ok := func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }
	cases := []struct {
		name, configured, header string
		want                     int
	}{
		{"not configured", "", "Bearer x", http.StatusServiceUnavailable},
		{"missing header", "secret", "", http.StatusUnauthorized},
		{"wrong token", "secret", "Bearer nope", http.StatusUnauthorized},
		{"right token", "secret", "Bearer secret", http.StatusOK},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			a := &App{cfg: Config{DeployToken: c.configured}}
			req := httptest.NewRequest(http.MethodPost, "/api/deploys", nil)
			if c.header != "" {
				req.Header.Set("Authorization", c.header)
			}
			rec := httptest.NewRecorder()
			a.requireToken(ok)(rec, req)
			if rec.Code != c.want {
				t.Errorf("status = %d, want %d", rec.Code, c.want)
			}
		})
	}
}

func TestBlockLinkLocal(t *testing.T) {
	if err := blockLinkLocal("tcp", "169.254.169.254:80", nil); err == nil {
		t.Error("metadata address should be blocked")
	}
	if err := blockLinkLocal("tcp", "93.184.216.34:443", nil); err != nil {
		t.Errorf("public address blocked: %v", err)
	}
}

package static_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/behinddwalls/scm/extension/auth"
	"github.com/behinddwalls/scm/extension/auth/static"
)

func TestProvider(t *testing.T) {
	tokens, err := static.ReadTokens(strings.NewReader(fmt.Sprintf(`[
		{"sha256": %q, "name": "Ada", "email": "ada@example.com", "access": "write", "repos": ["one", "two"]},
		{"sha256": %q, "name": "Robot", "access": "import", "repos": ["*"]}
	]`, static.Hash("ada-token"), static.Hash("robot-token"))))
	if err != nil {
		t.Fatal(err)
	}
	p, err := static.New(tokens)
	if err != nil {
		t.Fatal(err)
	}
	for _, token := range []string{"", "ada", "ada-token ", static.Hash("ada-token")} {
		if _, err := p.Authenticate(t.Context(), token); !errors.Is(err, auth.ErrUnauthenticated) {
			t.Errorf("Authenticate(%q) returned %v, want ErrUnauthenticated", token, err)
		}
	}
	ada, err := p.Authenticate(t.Context(), "ada-token")
	if err != nil || ada.Name != "Ada" || ada.Email != "ada@example.com" {
		t.Fatalf("Authenticate returned %+v, %v", ada, err)
	}
	robot, err := p.Authenticate(t.Context(), "robot-token")
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		caller auth.Identity
		repo   string
		want   auth.Access
	}{
		{ada, "one", auth.Write},
		{ada, "two", auth.Write},
		{ada, "three", auth.None},
		{robot, "three", auth.Import},
		{auth.Identity{ID: "someone", Name: "Ada"}, "one", auth.None},
	} {
		if got, err := p.Access(t.Context(), tt.caller, tt.repo); err != nil || got != tt.want {
			t.Errorf("Access(%s, %s) returned %v, %v, want %v", tt.caller.Name, tt.repo, got, err, tt.want)
		}
	}
}

func TestBadTokens(t *testing.T) {
	good := static.Token{SHA256: static.Hash("x"), Name: "Ada"}
	for name, tokens := range map[string][]static.Token{
		"plain token": {{SHA256: "secret", Name: "Ada"}},
		"upper case":  {{SHA256: strings.ToUpper(good.SHA256), Name: "Ada"}},
		"empty token": {{SHA256: static.Hash(""), Name: "Ada"}},
		"no name":     {{SHA256: good.SHA256}},
		"twice":       {good, good},
	} {
		if _, err := static.New(tokens); err == nil {
			t.Errorf("%s: New accepted it", name)
		}
	}
	for name, text := range map[string]string{
		"not JSON":       `tokens`,
		"unknown field":  `[{"token": "x"}]`,
		"unknown access": `[{"access": "admin"}]`,
		"two lists":      `[] []`,
	} {
		if _, err := static.ReadTokens(strings.NewReader(text)); err == nil {
			t.Errorf("%s: ReadTokens accepted it", name)
		}
	}
}

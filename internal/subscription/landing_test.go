package subscription

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestLandingRendersEnabledClientsInOrderWithoutThirdPartyResources(t *testing.T) {
	f := newFixture(t)
	created, err := f.svc.Create(context.Background(), f.userID, "phone", nil, "")
	if err != nil {
		t.Fatalf("create token: %v", err)
	}
	page, err := f.svc.Landing(context.Background(), created.Plaintext, "https://panel.example.com")
	if err != nil {
		t.Fatalf("render landing: %v", err)
	}
	body := string(page.Content)
	if page.Revision != 1 || !strings.Contains(body, "NetDock Subscription") || !strings.Contains(body, "navigator.clipboard") || !strings.Contains(body, "copy-fallback") {
		t.Fatalf("landing page = %+v body=%s", page, body)
	}
	clash := strings.Index(body, "format=clash")
	surge := strings.Index(body, "format=surge")
	links := strings.Index(body, "format=links")
	if clash < 0 || surge <= clash || links <= surge {
		t.Fatalf("client order is wrong: clash=%d surge=%d links=%d", clash, surge, links)
	}
	if strings.Contains(body, "format=singbox") || strings.Contains(body, "format=netdock") {
		t.Fatalf("disabled client was rendered: %s", body)
	}
	for _, forbidden := range []string{"<script src=", "<link rel=", "<img src=", "http://"} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("landing includes external resource %q: %s", forbidden, body)
		}
	}
}

func TestLandingUnavailableTokensCollapseToOneError(t *testing.T) {
	f := newFixture(t)
	created, err := f.svc.Create(context.Background(), f.userID, "", nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.svc.Revoke(context.Background(), created.Token.ID); err != nil {
		t.Fatal(err)
	}
	_, revoked := f.svc.Landing(context.Background(), created.Plaintext, "https://panel.example.com")
	_, unknown := f.svc.Landing(context.Background(), "unknown", "https://panel.example.com")
	if !errors.Is(revoked, ErrTokenNotFound) || !errors.Is(unknown, ErrTokenNotFound) || revoked.Error() != unknown.Error() {
		t.Fatalf("revoked=%v unknown=%v", revoked, unknown)
	}
}

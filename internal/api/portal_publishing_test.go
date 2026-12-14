package api

import (
	"encoding/json"
	"netdock/internal/auth"
	"strings"
	"testing"
)

func TestPortalVisibility(t *testing.T) {
	e := newAPIEnv(t)
	a := e.login(t)
	createAdmin(t, e, "reader", auth.RoleUser)
	u := e.loginAs(t, "reader", "correct horse battery staple")
	write := func(method, path, body string) string {
		r := e.do(t, method, "/api/v1/"+path, []byte(body), a.cookie, a.csrf)
		if r.Code >= 300 {
			t.Fatalf("%s %d %s", path, r.Code, r.Body)
		}
		var obj struct{ ID string }
		if r.Code == 201 {
			if err := json.Unmarshal(r.Body.Bytes(), &obj); err != nil {
				t.Fatal(err)
			}
		}
		return obj.ID
	}
	notice := write("POST", "announcements", `{"title":"later","enabled":true,"body":"secretbody","publish_at_ms":4102444800000,"rich":true}`)
	id := write("POST", "client-downloads", `{"name":"Test","platform":"macOS","url":"https://example.org","subscription_format":"clash","enabled":true}`)
	path := "client-downloads/" + id + "/guide"
	write("PUT", path, `{"guide":"draftcontent","enabled":false}`)
	read := func() string {
		r := e.do(t, "GET", "/api/v1/portal", nil, u.cookie, "")
		if r.Code != 200 {
			t.Fatal(r.Body)
		}
		return r.Body.String()
	}
	if data := read(); strings.Contains(data, "secretbody") || strings.Contains(data, "draftcontent") {
		t.Fatal("unpublished content visible")
	}
	if r := e.do(t, "PUT", "/api/v1/"+path, []byte(`{"guide":"x","enabled":true}`), u.cookie, u.csrf); r.Code != 403 {
		t.Fatal(r.Code)
	}
	write("PUT", path, `{"guide":"customguide","enabled":true}`)
	write("PATCH", "announcements/"+notice, `{"title":"now","enabled":true,"body":"secretbody","publish_at_ms":1000,"rich":true}`)
	if data := read(); !strings.Contains(data, "secretbody") || !strings.Contains(data, "customguide") || !strings.Contains(data, `"rich":true`) {
		t.Fatal(data)
	}
}

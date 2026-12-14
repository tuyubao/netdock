package api

import (
	"encoding/json"
	"net/http"
	"os"
	"sort"
	"testing"
	"time"
)

// Run separately from the normal suite so setup and unrelated tests don't distort RSS.
func TestOverviewLoad(t *testing.T) {
	if os.Getenv("NETDOCK_LOAD_TEST") != "1" {
		t.Skip("set NETDOCK_LOAD_TEST=1 to run")
	}
	e := newAPIEnv(t)
	login := e.login(t)
	_, err := e.db.Exec(`
 WITH RECURSIVE ids(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM ids WHERE n<999)
 INSERT INTO users(id,display_name,status,created_at_ms,updated_at_ms)
 SELECT 'sample-'||n,'sample-'||n,'ACTIVE',0,0 FROM ids;
 INSERT INTO user_credentials(id,user_id,inbound_id,protocol,runtime_key,secret_ciphertext,secret_nonce,key_version,desired_present,sync_state,generation,created_at_ms,updated_at_ms)
 SELECT id,id,'ib-1','trojan',id,x'00',x'00',1,1,'IN_SYNC',1,0,0 FROM users WHERE id LIKE 'sample-%';`)
	if err != nil {
		t.Fatal(err)
	}
	var samples []time.Duration
	var size int
	for i := 0; i < 31; i++ {
		start := time.Now()
		r := e.do(t, http.MethodGet, "/api/v2/overview?since_ms=0&until_ms=60000", nil, login.cookie, "")
		elapsed := time.Since(start)
		if r.Code != http.StatusOK {
			t.Fatalf("status %d", r.Code)
		}
		if i == 0 {
			var data overviewResponse
			if err := json.Unmarshal(r.Body.Bytes(), &data); err != nil || len(data.Users) != 1000 {
				t.Fatalf("users=%d err=%v", len(data.Users), err)
			}
			size = r.Body.Len()
			continue
		}
		samples = append(samples, elapsed)
	}
	sort.Slice(samples, func(i, j int) bool { return samples[i] < samples[j] })
	t.Logf("1000 users, 30 requests: median=%v p95=%v bytes=%d", samples[14], samples[28], size)
}

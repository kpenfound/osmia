package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/chromedp/chromedp"
)

const browserComparison = `{
"id":"bc_browser","design":{"project":"p_fake","session":"w_000","brief_revision":3},
"request":{"text":"Implement inline filters.","projects":[{"project":"p_fake","repository":"owner/app","settings_revision":1}]},
"order":"ko_browser","workstream":"w_attempt","kitchen":"ki_browser",
"workgroup_attempt":{"state":"handed","evidence":[{"field":"Starting commits","value":"abcdef at ratification","source":"seal.json"},{"field":"Owner waiting","value":"","source":""}]},
"kitchen_attempt":{"state":"accepted; execution unavailable","evidence":[{"field":"Starting commits","value":"123456 at clone creation","source":"clone inspection"},{"field":"Owner waiting","value":"","source":""},{"field":"Cost and coverage","value":"USD 1.25; approximate; helper coverage unavailable","source":"CLI observation"}]},
"workgroup_conversation":[{"kind":"response","text":"Workgroup answer."}],
"kitchen_conversation":[{"event":{"message":{"author":"chef","text":"Kitchen answer."}}}],
"decision":{"revision":0,"preference":"","reason":"","target":"","synthesis":""},
"limitations":"Starting commits may differ. Published attempts can see each other; isolation is not promised. Missing evidence is unavailable. PR resolution stays with the owner."
}`

func TestBrowserDesignActionsPinThePreviewAndRecoverLostKitchenResponse(t *testing.T) {
	t.Parallel()
	base := newFakeAPI(1).handler()
	var mu sync.Mutex
	var requests []map[string]any
	var paths []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v1/status":
			rec := httptest.NewRecorder()
			base.ServeHTTP(rec, r)
			var status map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &status); err != nil {
				t.Error(err)
			}
			stream := status["workstreams"].([]any)[0].(map[string]any)
			stream["kind"], stream["state"], stream["title"] = "design", "", "Inline filters"
			json.NewEncoder(w).Encode(status)
		case r.URL.Path == "/v1/design/w_000":
			writeJSON(w, `{"design":{"workstream":"w_000","project":"p_fake","brief_revision":3,"brief":"Implement inline filters.","projects":["p_fake"],"kind":"feature"}}`)
		case r.URL.Path == "/v1/design/w_000/conversation":
			writeJSON(w, `{"entries":[]}`)
		case r.URL.Path == "/v1/kitchens/connections":
			writeJSON(w, `{"kitchens":[{"kitchen":"ki_browser","name":"Desk","stale":true}]}`)
		case r.Method == "POST":
			var req map[string]any
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Error(err)
			}
			mu.Lock()
			requests = append(requests, req)
			paths = append(paths, r.URL.Path)
			count := len(requests)
			mu.Unlock()
			if count == 1 {
				w.WriteHeader(500)
				writeJSON(w, `{"error":{"code":"internal","message":"Response lost; retry this submission."}}`)
				return
			}
			if strings.HasSuffix(r.URL.Path, "/both") {
				writeJSON(w, browserComparison)
			} else {
				writeJSON(w, `{"order":{"id":"ko_browser"}}`)
			}
		case r.URL.Path == "/v1/comparisons/bc_browser":
			writeJSON(w, browserComparison)
		default:
			base.ServeHTTP(w, r)
		}
	}))
	t.Cleanup(server.Close)
	p := openBrowser(t)
	p.run(chromedp.Navigate(server.URL + "/#workstream=w_000"))
	p.awaitText("#design-brief", "Brief revision: 3")
	p.await("three explicit actions", `['design-start','design-give-kitchen','design-both'].every(id => !document.getElementById(id).disabled)`)
	p.await("offline kitchen choice", `document.querySelector('#design-kitchen option[value=ki_browser]')?.textContent.includes('offline')`)
	p.run(chromedp.SetValue("#design-kitchen", "ki_browser", chromedp.ByQuery))
	p.click("#design-give-kitchen")
	p.awaitText("#design-kitchen-result", "Response lost")
	p.run(chromedp.Reload())
	p.awaitText("#design-brief", "Brief revision: 3")
	p.await("kitchen choices after reload", `document.querySelector('#design-kitchen option[value=ki_browser]')`)
	p.run(chromedp.SetValue("#design-kitchen", "ki_browser", chromedp.ByQuery))
	p.click("#design-give-kitchen")
	p.awaitText("#design-kitchen-result", "accepted from brief revision 3")
	p.await("design conversation stays available", `!document.querySelector('[data-view=design]').hidden && !document.querySelector('#design-form textarea').disabled`)
	p.click("#design-both")
	p.awaitText("#comparison-content", "Pinned brief revision 3")
	mu.Lock()
	defer mu.Unlock()
	if len(requests) != 3 || !reflect.DeepEqual(requests[0], requests[1]) || requests[2]["brief_revision"] != float64(3) || requests[2]["kitchen"] != "ki_browser" || paths[2] != "/v1/design/w_000/both" {
		t.Fatalf("preview/retry requests: %+v %+v", requests, paths)
	}
}

func TestBrowserComparisonKeepsEvidenceAndOwnerChoiceAtPhoneAndDesktopWidths(t *testing.T) {
	t.Parallel()
	var out map[string]any
	if err := json.Unmarshal([]byte(browserComparison), &out); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	base := newFakeAPI(0).handler()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/comparisons" {
			writeJSON(w, `{"comparisons":[{"id":"bc_browser","text":"Implement inline filters.","design":{"brief_revision":3}}]}`)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/v1/comparisons/") {
			mu.Lock()
			defer mu.Unlock()
			if r.Method == "POST" {
				var req map[string]any
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					t.Error(err)
				}
				if !strings.HasSuffix(r.URL.Path, "/synthesis") {
					req["revision"] = float64(1)
					out["decision"] = req
				}
			}
			json.NewEncoder(w).Encode(out)
		} else {
			base.ServeHTTP(w, r)
		}
	}))
	t.Cleanup(server.Close)
	p := openBrowser(t)
	p.run(chromedp.EmulateViewport(1280, 900), chromedp.Navigate(server.URL+"/#comparison=bc_browser"))
	p.awaitText("#comparison-content", "Starting commits may differ")
	p.awaitText("#comparison-content", "Unavailable")
	p.awaitText("#comparison-content", "helper coverage unavailable")
	p.await("separate answers", `[...document.querySelectorAll('#comparison-content details')].some(e => e.textContent.includes('Workgroup answer.') && !e.textContent.includes('Kitchen answer.')) && [...document.querySelectorAll('#comparison-content details')].some(e => e.textContent.includes('Kitchen answer.') && !e.textContent.includes('Workgroup answer.'))`)
	p.run(chromedp.SetValue("#comparison-preference", "kitchen", chromedp.ByQuery))
	p.typeInto("#comparison-reason", "The API handles empty filters.")
	p.run(chromedp.SetValue("#comparison-target", "kitchen", chromedp.ByQuery))
	p.typeInto("#comparison-synthesis", "Combine the API with the workgroup layout.")
	p.click("#comparison-form button[type=submit]")
	p.awaitText("#comparison-form .result", "Owner decision recorded")
	p.click("#comparison-send-synthesis")
	p.awaitText("#comparison-result", "Synthesis instructions accepted in the kitchen conversation")
	p.run(chromedp.Reload())
	p.awaitText("#comparison-content", "The API handles empty filters.")
	p.awaitText("#comparison-content", "Synthesis for kitchen")
	p.eval(`location.hash = '#comparisons'`, nil)
	p.awaitText("#comparison-list", "Implement inline filters.")
	p.click("#comparison-list a")
	p.await("comparison view reopened", `!document.querySelector('[data-view=comparison]').hidden`)
	p.awaitText("#comparison-content", "Synthesis for kitchen")
	for _, size := range []struct {
		name          string
		width, height int64
	}{{"desktop", 1280, 900}, {"phone", 390, 844}} {
		p.run(chromedp.EmulateViewport(size.width, size.height))
		p.await("no horizontal page overflow", `document.documentElement.scrollWidth <= innerWidth && document.getElementById('main').scrollWidth <= document.getElementById('main').clientWidth`)
		var invalid int
		p.eval(`[...document.querySelectorAll('#comparison-form input, #comparison-form textarea, #comparison-form select')].filter(e => !document.querySelector('label[for="'+e.id+'"]')).length`, &invalid)
		if invalid != 0 {
			t.Fatal("comparison contains unlabelled controls")
		}
		if dir := os.Getenv("OSMIA_SCREENSHOTS"); dir != "" {
			var png []byte
			p.run(chromedp.Evaluate("document.getElementById('main').scrollTop = 0", nil), chromedp.CaptureScreenshot(&png))
			if err := os.MkdirAll(dir, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "comparison-"+size.name+".png"), png, 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
}

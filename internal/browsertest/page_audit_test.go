package browsertest

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/chromedp/chromedp"
)

func TestBrowserAuditPopoverTargets(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write([]byte(`<!doctype html><style>
  :root { color-scheme: dark; }
  button { box-sizing: border-box; border: 0; padding: 0; width: 100px; height: 44px; }
  #background { position: fixed; left: 100px; top: 100px; }
  #menu { position: fixed; inset: auto; left: 100px; top: 60px; margin: 0; padding: 0; border: 0; width: 100px; height: 44px; overflow: visible; }
  #extended { position: relative; height: 24px; margin-top: 10px; }
  #extended::after { content: ''; position: absolute; inset: -10px 0; }
  </style><button id="background">Conversation</button>
  <div id="menu" popover><button id="action">Create project</button></div>`))
	}))
	t.Cleanup(server.Close)
	p := openBrowser(t)
	p.Run(chromedp.EmulateViewport(390, 844), chromedp.Navigate(server.URL))
	p.Eval(`document.querySelector('#menu').showPopover()`, nil)
	check := func(want string) {
		t.Helper()
		var findings []string
		p.Eval(auditScript+`(true)`, &findings)
		if want == "" {
			if len(findings) != 0 {
				t.Fatalf("audit findings: %v", findings)
			}
			return
		}
		if len(findings) != 1 || !strings.Contains(findings[0], "a control under 44px") || !strings.Contains(findings[0], want) {
			t.Fatalf("audit findings = %v, want one undersized target naming %s", findings, want)
		}
	}
	check("")
	p.Eval(`document.querySelector('#action').style.height = '40px'`, nil)
	check("#action")
	p.Eval(`document.querySelector('#action').style.height = ''; document.querySelector('#action').id = 'extended'`, nil)
	check("")
	p.ClosePopovers()
	check("")
	p.Eval(`document.querySelector('#background').style.height = '40px'`, nil)
	check("#background")
	p.Eval(`document.querySelector('#background').style.height = ''; document.body.insertAdjacentHTML('beforeend', '<dialog><button id="dialog-action" style="height:40px">Continue</button></dialog>'); document.querySelector('dialog').showModal()`, nil)
	check("#dialog-action")
}

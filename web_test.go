package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"testing"
	"time"

	api "github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

func TestLoginPage(t *testing.T) {
	p := newProvider(nil, nil)
	defer p.close(t.Context())
	if expired := p.page(api.ManagementRequest{}); expired.StatusCode != 410 ||
		!bytes.Contains(expired.Body, []byte("重新发起")) || !bytes.Contains(expired.Body, []byte("Start again")) {
		t.Fatal("missing bilingual expired session notice")
	}
	login, err := p.StartLogin(t.Context(), api.AuthLoginStartRequest{})
	if err != nil {
		t.Fatal(err)
	}
	page := p.page(api.ManagementRequest{Query: url.Values{"state": {login.State}}})
	if page.StatusCode != 200 || !bytes.Contains(page.Body, []byte(keyPattern.String())) ||
		!bytes.Contains(page.Body, []byte(`id="language"`)) || page.Headers.Get("Cache-Control") != "no-store" {
		t.Fatal("invalid login page")
	}
	t.Run("LanguageSwitch", func(t *testing.T) {
		browser := os.Getenv("CPA_TEST_BROWSER")
		if browser == "" {
			t.Skip("set CPA_TEST_BROWSER to a Chromium executable for the UI test")
		}
		const check = `<script>
Object.defineProperty(navigator, 'languages', {value: ['en-US']});
window.addEventListener('load', () => {
 const get = id => document.getElementById(id);
 if (document.documentElement.lang !== 'en' || get('save').textContent !== 'Save API key') return;
 get('key').value = 'sk-sp-masked-****';
 get('key').dispatchEvent(new Event('input'));
 if (!get('hint').textContent.includes('masked')) return;
 get('language').click();
 if (document.documentElement.lang !== 'zh-CN' || get('key').value !== 'sk-sp-masked-****' ||
     !get('hint').textContent.includes('脱敏') || get('save').textContent !== '保存 API Key') return;
 get('edit').click();
 get('language').click();
 if (get('title').textContent !== 'Update an account' || get('existing').hidden) return;
 document.body.dataset.test = 'passed';
});
</script>`
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			for name, values := range page.Headers {
				w.Header()[name] = values
			}
			w.Write(bytes.Replace(page.Body, []byte("<script>"), []byte(check+"<script>"), 1))
		}))
		defer server.Close()
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		defer cancel()
		out, err := exec.CommandContext(ctx, browser, "--headless", "--disable-background-networking", "--no-first-run",
			"--user-data-dir="+t.TempDir(), "--dump-dom", server.URL+login.URL).Output()
		if err != nil || !bytes.Contains(out, []byte(`data-test="passed"`)) {
			t.Fatalf("language switch check failed (browser error: %v)", err)
		}
	})
}

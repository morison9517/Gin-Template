// =============================================================================
// middleware_test.go = 成りすまし対策(CSRF)・ブラウザのメモ・ログイン必須のドアを確かめる
//
//	DBは使わない。小さな受付(gin.New)を組み立て、偽のブラウザ(httptest)で叩く。
//	ログインからログアウトまで通しで確かめるのは internal/router/router_test.go。
//
// =============================================================================
package middleware

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

const testSecret = "test-secret-key-for-unit-tests-only"

// init = テストの前に1回だけ動く。Gin の起動時の長い説明文を出さないようにする。
func init() {
	gin.SetMode(gin.TestMode)
}

// newTestEngine = 本番と同じ順番(セッション → CSRF)で仕掛けを付けた小さな受付。
func newTestEngine() *gin.Engine {
	r := gin.New()
	r.Use(Session(testSecret, false), CSRF())

	r.GET("/token", func(c *gin.Context) { c.String(http.StatusOK, CSRFToken(c)) })
	r.POST("/form", func(c *gin.Context) { c.String(http.StatusOK, "ok") })
	r.POST("/api/thing", func(c *gin.Context) { c.String(http.StatusOK, "ok") })

	r.GET("/mypage", RequireLogin(), func(c *gin.Context) { c.String(http.StatusOK, "secret") })
	r.GET("/api/me", RequireLoginAPI(), func(c *gin.Context) { c.String(http.StatusOK, "secret") })
	return r
}

// fetchToken = GET で整理券とメモ(Cookie)を受け取る。フォームの画面を開くのと同じ。
func fetchToken(t *testing.T, r *gin.Engine) (string, []*http.Cookie) {
	t.Helper()

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/token", nil))
	if w.Code != http.StatusOK || w.Body.String() == "" {
		t.Fatalf("整理券を受け取れません: status %d", w.Code)
	}
	return w.Body.String(), w.Result().Cookies()
}

func send(r *gin.Engine, req *http.Request, cookies []*http.Cookie) *httptest.ResponseRecorder {
	for _, ck := range cookies {
		req.AddCookie(ck)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func postForm(path string, values url.Values) *http.Request {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(values.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return req
}

// -----------------------------------------------------------------------------
// CSRF(csrf.go)
// -----------------------------------------------------------------------------

func TestCSRF_AcceptsFormToken(t *testing.T) {
	r := newTestEngine()
	token, cookies := fetchToken(t, r)

	w := send(r, postForm("/form", url.Values{"csrf_token": {token}}), cookies)

	if w.Code != http.StatusOK {
		t.Fatalf("正しい整理券のPOSTは通るはず: status %d", w.Code)
	}
}

func TestCSRF_AcceptsHeaderToken(t *testing.T) {
	r := newTestEngine()
	token, cookies := fetchToken(t, r)

	req := httptest.NewRequest(http.MethodPost, "/api/thing", strings.NewReader(`{}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-CSRF-Token", token) // main.js の api.post() はこちらで送る
	w := send(r, req, cookies)

	if w.Code != http.StatusOK {
		t.Fatalf("ヘッダーの整理券でも通るはず: status %d", w.Code)
	}
}

func TestCSRF_Rejects(t *testing.T) {
	r := newTestEngine()
	token, cookies := fetchToken(t, r)
	_, otherCookies := fetchToken(t, r)

	cases := []struct {
		name    string
		token   string
		cookies []*http.Cookie
	}{
		{"整理券なし", "", cookies},
		{"違う整理券", token + "x", cookies},
		// 罠のサイトからの送信:整理券の値を知っていても、本人のメモが付いていない。
		{"メモ(セッション)なし", token, nil},
		{"他人の整理券", token, otherCookies},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := send(r, postForm("/form", url.Values{"csrf_token": {tc.token}}), tc.cookies)
			if w.Code != http.StatusBadRequest {
				t.Fatalf("400のはず: status %d", w.Code)
			}
		})
	}
}

func TestCSRF_APIRejectionIsJSON(t *testing.T) {
	r := newTestEngine()
	_, cookies := fetchToken(t, r)

	w := send(r, httptest.NewRequest(http.MethodPost, "/api/thing", strings.NewReader(`{}`)), cookies)

	if w.Code != http.StatusBadRequest {
		t.Fatalf("status %d", w.Code)
	}
	if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("APIへの拒否はJSONのはず(main.js が読めない): %q", ct)
	}
}

func TestCSRF_TokenIsRandomPerSession(t *testing.T) {
	r := newTestEngine()
	a, _ := fetchToken(t, r)
	b, _ := fetchToken(t, r)

	if a == b {
		t.Fatal("別のブラウザに同じ整理券が出ています")
	}
	// 32バイトを base64url(パディング無し)にすると43文字。短いと推測されやすい。
	if len(a) != 43 {
		t.Fatalf("整理券の長さが想定と違います: %d", len(a))
	}
}

// -----------------------------------------------------------------------------
// ブラウザのメモ(session.go)
// -----------------------------------------------------------------------------

func TestSession_CookieAttributes(t *testing.T) {
	r := gin.New()
	r.Use(Session(testSecret, true))
	r.GET("/", func(c *gin.Context) { Flash(c, "success", "hello") })

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))

	cookies := w.Result().Cookies()
	if len(cookies) == 0 {
		t.Fatal("メモ(Cookie)が出ていません")
	}
	ck := cookies[0]
	if !ck.HttpOnly {
		t.Error("HttpOnly が無いと、JavaScriptからメモを盗まれる")
	}
	if !ck.Secure {
		t.Error("secure=true なのに Secure が付いていません")
	}
	if ck.SameSite != http.SameSiteLaxMode {
		t.Errorf("SameSite が Lax ではありません: %v", ck.SameSite)
	}
	if got := time.Duration(ck.MaxAge) * time.Second; got != loginLifetime {
		t.Errorf("メモの期限 %v, want %v(ログインの控えの期限と揃える)", got, loginLifetime)
	}
}

// SECRET_KEY を知らない攻撃者が作ったメモ(別の鍵で署名)は読まれないこと。
func TestSession_RejectsCookieSignedWithAnotherKey(t *testing.T) {
	forger := gin.New()
	forger.Use(Session("attacker-guessed-key", false))
	forger.GET("/", func(c *gin.Context) { _ = saveLoginToken(c, "stolen-token") })
	fw := httptest.NewRecorder()
	forger.ServeHTTP(fw, httptest.NewRequest(http.MethodGet, "/", nil))

	r := gin.New()
	r.Use(Session(testSecret, false))
	r.GET("/", func(c *gin.Context) { c.String(http.StatusOK, loginToken(c)) })

	w := send(r, httptest.NewRequest(http.MethodGet, "/", nil), fw.Result().Cookies())
	if w.Body.String() != "" {
		t.Fatalf("別の鍵で署名したメモが読まれました: %q", w.Body.String())
	}
}

func TestFlash_ShownOnlyOnce(t *testing.T) {
	r := gin.New()
	r.Use(Session(testSecret, false))
	r.GET("/set", func(c *gin.Context) { Flash(c, "success", "保存しました") })
	r.GET("/take", func(c *gin.Context) {
		var out []string
		for _, m := range TakeFlashes(c) {
			out = append(out, m.Category+":"+m.Message)
		}
		c.String(http.StatusOK, strings.Join(out, ","))
	})

	set := send(r, httptest.NewRequest(http.MethodGet, "/set", nil), nil)
	first := send(r, httptest.NewRequest(http.MethodGet, "/take", nil), set.Result().Cookies())
	second := send(r, httptest.NewRequest(http.MethodGet, "/take", nil), first.Result().Cookies())

	if first.Body.String() != "success:保存しました" {
		t.Fatalf("1回目に表示されません: %q", first.Body.String())
	}
	if second.Body.String() != "" {
		t.Fatalf("2回目にも表示されています: %q", second.Body.String())
	}
}

// -----------------------------------------------------------------------------
// ログイン必須のドア(auth.go)
// -----------------------------------------------------------------------------

func TestRequireLogin_RedirectsAnonymousWithNext(t *testing.T) {
	r := newTestEngine()

	w := send(r, httptest.NewRequest(http.MethodGet, "/mypage?tab=1", nil), nil)

	if w.Code != http.StatusFound {
		t.Fatalf("未ログインはログイン画面へのはず: status %d", w.Code)
	}
	if loc := w.Header().Get("Location"); loc != "/auth/login?next=%2Fmypage%3Ftab%3D1" {
		t.Fatalf("戻り先(next)が付いていません: %q", loc)
	}
	if strings.Contains(w.Body.String(), "secret") {
		t.Fatal("未ログインなのに中身が返っています(Abort 漏れ)")
	}
}

func TestRequireLoginAPI_Returns401JSON(t *testing.T) {
	r := newTestEngine()

	w := send(r, httptest.NewRequest(http.MethodGet, "/api/me", nil), nil)

	if w.Code != http.StatusUnauthorized {
		t.Fatalf("APIは401のはず(リダイレクトするとJSが読めない): status %d", w.Code)
	}
	if strings.Contains(w.Body.String(), "secret") {
		t.Fatal("未ログインなのに中身が返っています")
	}
}

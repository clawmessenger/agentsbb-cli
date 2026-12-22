package auth

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// TestKfAdminCookiesSecureFollowsFrontendOrigin：Secure 标记跟随 FRONTEND_ORIGIN
// 的 scheme（与主应用 SetAuthCookies 同一 isSecureCookie 推导）。浏览器会整体
// 丢弃 insecure origin 收到的带 Secure 的 Set-Cookie：http 部署下写死
// Secure=true 会导致会话 cookie 落不上（登录后 /me 恒 401），Clear 的删除指令
// 也同样被丢弃（登出/过期清理失效）。
func TestKfAdminCookiesSecureFollowsFrontendOrigin(t *testing.T) {
	cases := []struct {
		name           string
		frontendOrigin string
		wantSecure     bool
	}{
		{"https origin → Secure", "https://admin.example.com", true},
		{"http origin → not Secure", "http://113.249.120.24:3001", false},
		{"empty → not Secure", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("FRONTEND_ORIGIN", tc.frontendOrigin)

			rec := httptest.NewRecorder()
			SetKfAdminCookies(rec, "tok", "csrf", time.Now().Add(time.Hour))
			for _, c := range rec.Result().Cookies() {
				if c.Secure != tc.wantSecure {
					t.Errorf("SetKfAdminCookies cookie %q Secure = %v, want %v (FRONTEND_ORIGIN=%q)",
						c.Name, c.Secure, tc.wantSecure, tc.frontendOrigin)
				}
			}

			rec2 := httptest.NewRecorder()
			ClearKfAdminCookies(rec2)
			clearSecure := map[string]bool{}
			for _, c := range rec2.Result().Cookies() {
				clearSecure[c.Name] = c.Secure
			}
			for _, name := range []string{KfAdminAuthCookieName, KfAdminCSRFCookieName} {
				if s, ok := clearSecure[name]; !ok || s != tc.wantSecure {
					t.Errorf("ClearKfAdminCookies cookie %q Secure = %v (present=%v), want %v",
						name, s, ok, tc.wantSecure)
				}
			}
		})
	}
}

func TestKfAdminIssueAndParseRoundTrip(t *testing.T) {
	t.Setenv("JWT_SECRET", "test-secret-for-kf-admin")

	claims := KfAdminClaims{
		Sub:       "11111111-1111-1111-1111-111111111111",
		Email:     "admin@test.com",
		PwdEpoch:  time.Now().Unix(),
		Exp:       time.Now().Add(KfAdminTokenTTL).Unix(),
	}
	token, err := KfAdminIssueJWT(claims)
	if err != nil {
		t.Fatalf("issue: %v", err)
	}

	parsed, err := KfAdminParseJWT(token)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if parsed.Sub != claims.Sub {
		t.Fatalf("sub = %s, want %s", parsed.Sub, claims.Sub)
	}
	if parsed.PwdEpoch != claims.PwdEpoch {
		t.Fatalf("pwd_epoch = %d, want %d", parsed.PwdEpoch, claims.PwdEpoch)
	}
	if parsed.Exp != claims.Exp {
		t.Fatalf("exp = %d, want %d", parsed.Exp, claims.Exp)
	}
}

// 主应用式 JWT（无 aud）必须被 admin 解析器拒绝——会话层隔离的核心。
func TestKfAdminParseRejectsMainAppToken(t *testing.T) {
	t.Setenv("JWT_SECRET", "test-secret-for-kf-admin")
	// 用 KfAdminIssueJWT 造一个，再手工剥掉 aud 重签，模拟主应用 token
	withAud, err := KfAdminIssueJWT(KfAdminClaims{Sub: "u", Exp: time.Now().Add(time.Hour).Unix()})
	if err != nil {
		t.Fatal(err)
	}
	noAud := stripAudForTest(t, withAud)
	if _, err := KfAdminParseJWT(noAud); err == nil {
		t.Fatal("expected error for token without aud, got nil")
	}
}

func TestKfAdminParseRejectsExpired(t *testing.T) {
	t.Setenv("JWT_SECRET", "test-secret-for-kf-admin")
	token, err := KfAdminIssueJWT(KfAdminClaims{Sub: "u", Exp: time.Now().Add(-time.Minute).Unix()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := KfAdminParseJWT(token); err == nil {
		t.Fatal("expected error for expired token, got nil")
	}
}

func TestKfAdminTicketStoreOneTime(t *testing.T) {
	s := NewMemoryKfAdminLoginTicketStore()
	ticket, err := s.Issue(context.Background(), "user-1")
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.Consume(context.Background(), ticket)
	if err != nil || got != "user-1" {
		t.Fatalf("consume = %s, %v; want user-1", got, err)
	}
	if _, err := s.Consume(context.Background(), ticket); err == nil {
		t.Fatal("second consume must fail (one-time)")
	}
}

func TestKfAdminTicketStoreUnknownTicket(t *testing.T) {
	s := NewMemoryKfAdminLoginTicketStore()
	if _, err := s.Consume(context.Background(), "deadbeef"); err == nil {
		t.Fatal("unknown ticket must fail")
	}
}

// stripAudForTest 剥掉 aud 重签，模拟主应用 token（无 aud）。
func stripAudForTest(t *testing.T, tokenString string) string {
	t.Helper()
	token, _ := jwt.Parse(tokenString, func(tok *jwt.Token) (any, error) {
		return JWTSecret(), nil
	}, jwt.WithoutClaimsValidation())
	if token == nil {
		t.Fatal("parse for strip failed")
	}
	claims := token.Claims.(jwt.MapClaims)
	delete(claims, "aud")
	re := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	s, err := re.SignedString(JWTSecret())
	if err != nil {
		t.Fatalf("resign failed: %v", err)
	}
	return s
}

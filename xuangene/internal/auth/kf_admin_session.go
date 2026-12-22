package auth

import (
	"net/http"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// 管理端会话常量（spec §4.1.2）。Cookie 与主应用完全隔离。
const (
	KfAdminAuthCookieName = "kf_admin_session"
	KfAdminCSRFCookieName = "kf_admin_csrf"
	KfAdminAudience       = "kf-admin"
	KfAdminTokenTTL       = 2 * time.Hour
	KfAdminIdleTimeout    = 30 * time.Minute
	KfAdminTicketTTL      = 5 * time.Minute
)

// KfAdminClaims：aud=kf-admin 的会话声明。Exp 为绝对过期（Unix 秒）。
type KfAdminClaims struct {
	Sub        string
	Email      string
	PwdEpoch   int64
	LastActive int64
	Exp        int64
}

func KfAdminIssueJWT(c KfAdminClaims) (string, error) {
	now := time.Now()
	if c.LastActive == 0 {
		c.LastActive = now.Unix()
	}
	if c.Exp == 0 {
		c.Exp = now.Add(KfAdminTokenTTL).Unix()
	}
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"sub":         c.Sub,
		"email":       c.Email,
		"aud":         KfAdminAudience,
		"iat":         now.Unix(),
		"exp":         c.Exp,
		"pwd_epoch":   c.PwdEpoch,
		"last_active": c.LastActive,
	})
	return token.SignedString(JWTSecret())
}

// KfAdminParseJWT 校验签名、aud、exp；返回含 Exp/LastActive 的 claims。
func KfAdminParseJWT(tokenString string) (*KfAdminClaims, error) {
	token, err := jwt.Parse(tokenString, func(token *jwt.Token) (any, error) {
		if _, ok := token.Method.(*jwt.SigningMethodHMAC); !ok {
			return nil, jwt.ErrSignatureInvalid
		}
		return JWTSecret(), nil
	}, jwt.WithAudience(KfAdminAudience), jwt.WithExpirationRequired())
	if err != nil || !token.Valid {
		return nil, jwt.ErrTokenInvalidClaims
	}
	claims, ok := token.Claims.(jwt.MapClaims)
	if !ok {
		return nil, jwt.ErrTokenInvalidClaims
	}
	sub, _ := claims["sub"].(string)
	if sub == "" {
		return nil, jwt.ErrTokenInvalidClaims
	}
	email, _ := claims["email"].(string)
	pwdEpoch, _ := claims["pwd_epoch"].(float64)
	lastActive, _ := claims["last_active"].(float64)
	exp, _ := claims["exp"].(float64)
	return &KfAdminClaims{
		Sub:        sub,
		Email:      email,
		PwdEpoch:   int64(pwdEpoch),
		LastActive: int64(lastActive),
		Exp:        int64(exp),
	}, nil
}

// SetKfAdminCookies 写 session（HttpOnly）+ csrf（JS 可读）cookie。
// Secure 跟随 FRONTEND_ORIGIN 的 scheme（复用 isSecureCookie，与主应用 cookie
// 同源）——浏览器会整体丢弃 insecure origin 收到的带 Secure 标记的 Set-Cookie：
// http 部署若写死 Secure=true，会话 cookie 落不上（登录后 /me 恒 401），登出/
// 过期清理（ClearKfAdminCookies）的删除指令同样被丢弃。生产 HTTPS 部署必须
// 配置 FRONTEND_ORIGIN=https://...（主应用 cookie 依赖同一约束）。
func SetKfAdminCookies(w http.ResponseWriter, token, csrfToken string, expires time.Time) {
	http.SetCookie(w, &http.Cookie{
		Name:     KfAdminAuthCookieName,
		Value:    token,
		Path:     "/api/kf/admin",
		Expires:  expires,
		HttpOnly: true,
		Secure:   isSecureCookie(),
		SameSite: http.SameSiteStrictMode,
	})
	http.SetCookie(w, &http.Cookie{
		Name:     KfAdminCSRFCookieName,
		Value:    csrfToken,
		Path:     "/",
		Expires:  expires,
		HttpOnly: false,
		Secure:   isSecureCookie(),
		SameSite: http.SameSiteStrictMode,
	})
}

// ClearKfAdminCookies 登出/过期时清 cookie。Secure 必须与 Set 用同一推导：
// http 部署下带 Secure 的删除指令会被浏览器整体丢弃（见 SetKfAdminCookies
// 注释），cookie 删不掉表现为登出后仍"已登录"。
func ClearKfAdminCookies(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name: KfAdminAuthCookieName, Value: "", Path: "/api/kf/admin",
		MaxAge: -1, HttpOnly: true, Secure: isSecureCookie(), SameSite: http.SameSiteStrictMode,
	})
	http.SetCookie(w, &http.Cookie{
		Name: KfAdminCSRFCookieName, Value: "", Path: "/",
		MaxAge: -1, HttpOnly: false, Secure: isSecureCookie(), SameSite: http.SameSiteStrictMode,
	})
}

// KfAdminValidateCSRF：cookie 值与 X-CSRF-Token 头 constant-time 比对。
func KfAdminValidateCSRF(r *http.Request) bool {
	cookie, err := r.Cookie(KfAdminCSRFCookieName)
	if err != nil || cookie.Value == "" {
		return false
	}
	header := r.Header.Get("X-CSRF-Token")
	return subtleConstEq(cookie.Value, header)
}

// KfAdminCSRFCookieValue 读取现有 csrf cookie（滑动续期时复用）。
func KfAdminCSRFCookieValue(r *http.Request) string {
	cookie, err := r.Cookie(KfAdminCSRFCookieName)
	if err != nil {
		return ""
	}
	return cookie.Value
}

func subtleConstEq(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	var v byte
	for i := 0; i < len(a); i++ {
		v |= a[i] ^ b[i]
	}
	return v == 0
}

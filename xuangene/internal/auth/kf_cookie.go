package auth

// KfSecureCookie 暴露 isSecureCookie 供二开 cookie 复用同一 Secure 口径
// （跟随 FRONTEND_ORIGIN 的 scheme），避免另写一份推导产生漂移。
func KfSecureCookie() bool { return isSecureCookie() }

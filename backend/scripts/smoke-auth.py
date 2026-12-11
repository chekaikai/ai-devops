"""临时冒烟脚本：验证 Go 版鉴权链路与 Node 版行为一致。"""
import json
import urllib.request
import http.cookiejar

BASE = "http://localhost:8081"
jar = http.cookiejar.CookieJar()
opener = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(jar))


def call(method, path, body=None, token=None):
    data = json.dumps(body).encode() if body is not None else None
    req = urllib.request.Request(BASE + path, data=data, method=method)
    req.add_header("Content-Type", "application/json")
    if token:
        req.add_header("Authorization", "Bearer " + token)
    try:
        with opener.open(req) as resp:
            raw = resp.read()
            return resp.status, json.loads(raw) if raw else None
    except urllib.error.HTTPError as e:
        raw = e.read()
        return e.code, json.loads(raw) if raw else None


def check(name, ok, extra=""):
    print(("PASS " if ok else "FAIL ") + name + ("  " + extra if extra else ""))
    return ok


def call_with_raw_cookie(name, value, path="/api/auth/refresh"):
    """绕过 cookie jar 直接带旧 cookie，模拟攻击者拿着已轮换的令牌重放。"""
    req = urllib.request.Request(BASE + path, data=b"", method="POST")
    req.add_header("Cookie", f"{name}={value}")
    opener_no_jar = urllib.request.build_opener()
    try:
        with opener_no_jar.open(req) as resp:
            return resp.status, json.loads(resp.read() or b"null")
    except urllib.error.HTTPError as e:
        raw = e.read()
        return e.code, json.loads(raw) if raw else None


results = []

# 1. 未带令牌访问受保护接口
status, body = call("GET", "/api/ping")
results.append(check("未登录访问 /api/ping 返回 401", status == 401, f"status={status}"))

# 2. 错误口令
status, body = call("POST", "/api/auth/login", {"email": "admin@pcxx.local", "password": "wrong"})
results.append(check("错误口令返回 401", status == 401, f"status={status} code={body.get('error', {}).get('code') if body else None}"))

# 3. 正确登录
status, body = call("POST", "/api/auth/login", {"email": "admin@pcxx.local", "password": "Admin@12345"})
ok = status == 200 and body and body["user"]["role"] == "admin"
results.append(check("管理员登录成功", bool(ok), f"status={status}"))
token = body["accessToken"]

cookies = {c.name: c.value for c in jar}
results.append(check("下发 httpOnly refresh cookie", "pcxx_rt" in cookies))

# 4. 带令牌访问
status, body = call("GET", "/api/ping", token=token)
results.append(check("带令牌访问 /api/ping 返回 200", status == 200, f"status={status}"))

# 5. /auth/me
status, body = call("GET", "/api/auth/me", token=token)
ok = status == 200 and body["user"]["email"] == "admin@pcxx.local"
results.append(check("/auth/me 返回当前用户", bool(ok), f"status={status}"))

# 6. 刷新
old_refresh = cookies["pcxx_rt"]
status, body = call("POST", "/api/auth/refresh")
ok = status == 200 and body.get("accessToken")
results.append(check("refresh 换取新 access token", bool(ok), f"status={status}"))
new_token = body["accessToken"] if ok else None

# 7. 旧 refresh token 重放应被拒（显式携带已轮换的旧值）
status, body = call_with_raw_cookie("pcxx_rt", old_refresh)
results.append(check("旧 refresh token 重放被拒", status == 401, f"status={status}"))

# 8. 新 access token 可用
if new_token:
    status, _ = call("GET", "/api/ping", token=new_token)
    results.append(check("刷新后的 access token 可用", status == 200, f"status={status}"))

# 9. 伪造令牌
status, _ = call("GET", "/api/ping", token="not-a-jwt")
results.append(check("伪造令牌返回 401", status == 401, f"status={status}"))

print()
print(f"{sum(results)}/{len(results)} 通过")

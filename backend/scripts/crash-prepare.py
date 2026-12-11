"""崩溃恢复验证的第一步：创建并批准一个发布单，把上下文写到 /tmp/crash-ctx.json。

随后由外部脚本 kill -9 进程，再重启，检查该发布单是否被收敛为 failed。
"""
import json
import sys
import time
import http.cookiejar
import urllib.request
import urllib.error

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
        with opener.open(req, timeout=30) as resp:
            raw = resp.read()
            return resp.status, json.loads(raw) if raw else None
    except urllib.error.HTTPError as e:
        return e.code, None


def login(email, password):
    status, body = call("POST", "/api/auth/login", {"email": email, "password": password})
    if status != 200:
        sys.exit(f"登录失败 {email}")
    return body["accessToken"]


operator = login("operator@pcxx.local", "Ops@12345")
approver = login("approver@pcxx.local", "Approver@12345")
admin = login("admin@pcxx.local", "Admin@12345")

status, body = call("GET", "/api/services", token=operator)
target = next(s for s in body["items"] if s["targets"])
env = target["targets"][0]["env"]

version = "v7.7." + str(int(time.time()) % 10000)
status, body = call("POST", "/api/releases",
                    {"serviceId": target["id"], "env": env, "version": version, "branch": "master"},
                    token=operator)
release = body["release"]

status, body = call("GET", "/api/approvals?status=pending", token=approver)
approval = next(a for a in body["items"] if a["releaseId"] == release["id"])
status, body = call("POST", f"/api/approvals/{approval['id']}/approve", {"comment": "崩溃恢复测试"}, token=approver)

with open("/tmp/crash-ctx.json", "w") as fh:
    json.dump({"releaseId": release["id"], "token": admin, "version": version,
               "approvedStatus": body["release"]["status"]}, fh)

print(f"release={release['id']} version={version} status={body['release']['status']}")

"""用户与权限管理 + 管理员自审批 冒烟测试。

覆盖两件事：
1. 管理员可以审批自己提交的发布单（旧规则一律 403），但非管理员仍受职责分离约束；
2. 账号 CRUD / 角色分配 / 重置密码 / 改自己密码，以及权限变更即时生效。
"""
import http.cookiejar
import json
import random
import sys
import time
import urllib.error
import urllib.request

BASE = "http://localhost:8081"
jar = http.cookiejar.CookieJar()
opener = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(jar))
results = []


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
        raw = e.read()
        return e.code, json.loads(raw) if raw else None


def check(name, ok, extra=""):
    print(("PASS " if ok else "FAIL ") + name + ("  " + extra if extra else ""))
    results.append(bool(ok))


def login(email, password):
    status, body = call("POST", "/api/auth/login", {"email": email, "password": password})
    return status, body


# ── 登录四种角色 ────────────────────────────────────────────
status, body = login("admin@pcxx.local", "Admin@12345")
check("管理员登录", status == 200 and body["user"]["role"] == "admin", f"status={status}")
if status != 200:
    sys.exit(1)
admin = body["accessToken"]
admin_id = body["user"]["id"]

status, body = login("viewer@pcxx.local", "Viewer@12345")
check("只读账号登录", status == 200, f"status={status}")
viewer = body["accessToken"] if status == 200 else ""

# ── 账号名登录（不强制填完整邮箱）────────────────────────────
status, body = call("POST", "/api/auth/login", {"account": "admin", "password": "Admin@12345"})
check("前端 account 字段可用账号名登录", status == 200 and (body or {}).get("user", {}).get("role") == "admin", f"status={status}")

status, _ = call("POST", "/api/auth/login", {"account": "admin@pcxx.local", "password": "Admin@12345"})
check("账号框仍兼容完整邮箱", status == 200, f"status={status}")

status, _ = call("POST", "/api/auth/login", {"account": "no-such-user", "password": "Admin@12345"})
check("不存在的账号被拒（401）", status == 401, f"status={status}")

# ── 一、管理员自审批 ────────────────────────────────────────
status, body = call("GET", "/api/services", token=admin)
services = body.get("items", []) if status == 200 else []
combos = [(s["id"], t["env"]) for s in services for t in s.get("targets", [])]

release = None
version = "v9." + str(int(time.time()) % 10000) + ".1"
for sid, env in combos:
    status, body = call("POST", "/api/releases", {
        "serviceId": sid, "env": env, "version": version, "branch": "release/self-approve",
    }, token=admin)
    if status == 201:
        release = body["release"]
        break
check("管理员提交发布单（201）", release is not None, f"combos={len(combos)}")

if release:
    status, body = call("GET", "/api/approvals?status=pending", token=admin)
    entry = next((x for x in (body or {}).get("items", []) if x["releaseId"] == release["id"]), None)
    check("待办列表出现该发布单", entry is not None, f"status={status}")
    if entry:
        status, body = call("POST", f"/api/approvals/{entry['id']}/approve",
                            {"comment": "管理员自审回归"}, token=admin)
        ok = status == 200 and (body or {}).get("release", {}).get("status") in ("approved", "deploying", "success")
        check("管理员可审批自己提交的单（200）", ok, f"status={status}")

# 审计里必须留下自审标注
status, body = call("GET", "/api/audit?limit=100", token=admin)
audit_text = json.dumps(body, ensure_ascii=False)
check("自审操作在审计中标注", "管理员自审" in audit_text, f"status={status}")

# ── 二、用户管理权限隔离 ────────────────────────────────────
status, _ = call("GET", "/api/users", token=viewer)
check("只读账号不能查看用户列表（403）", status == 403, f"status={status}")

status, _ = call("POST", "/api/users", {"email": "x@y.com", "name": "x", "password": "12345678", "role": "viewer"}, token=viewer)
check("只读账号不能创建用户（403）", status == 403, f"status={status}")

status, body = call("GET", "/api/users", token=admin)
items = (body or {}).get("items", [])
check("管理员可列出用户", status == 200 and len(items) >= 4, f"status={status} count={len(items)}")
check("用户列表不返回密码哈希", "passwordHash" not in json.dumps(body) and "password_hash" not in json.dumps(body))

# ── 三、创建账号与参数校验 ──────────────────────────────────
suffix = f"{int(time.time())}{random.randint(100, 999)}"
email = f"smoke.user.{suffix}@example.local"
init_pw = "InitPass@2026"

status, _ = call("POST", "/api/users",
                 {"email": email, "name": "冒烟用户", "password": "short", "role": "viewer"}, token=admin)
check("弱密码被拒（422）", status == 422, f"status={status}")

status, _ = call("POST", "/api/users",
                 {"email": email, "name": "冒烟用户", "password": init_pw, "role": "superuser"}, token=admin)
check("非法角色被拒（422）", status == 422, f"status={status}")

status, body = call("POST", "/api/users",
                    {"email": email, "name": "冒烟用户", "password": init_pw, "role": "viewer"}, token=admin)
created = (body or {}).get("user") if status == 201 else None
check("创建账号（201）", created is not None, f"status={status}")
if not created:
    print(json.dumps(body, ensure_ascii=False)[:400])
    sys.exit(1)
user_id = created["id"]

status, _ = call("POST", "/api/users",
                 {"email": email, "name": "重复", "password": init_pw, "role": "viewer"}, token=admin)
check("重复邮箱被拒（409）", status == 409, f"status={status}")

status, body = login(email, init_pw)
check("新账号可用初始密码登录", status == 200, f"status={status}")
user_token = body["accessToken"] if status == 200 else ""

# ── 四、分配权限与即时生效 ──────────────────────────────────
status, body = call("PATCH", f"/api/users/{user_id}",
                    {"email": email, "name": "冒烟用户", "role": "operator"}, token=admin)
ok = status == 200 and (body or {}).get("user", {}).get("role") == "operator"
check("分配角色 viewer → operator（200）", ok, f"status={status}")

if user_token:
    status, body = call("GET", "/api/ping", token=user_token)
    check("角色变更后旧令牌立即读到新角色", (body or {}).get("user", {}).get("role") == "operator",
          f"status={status} role={(body or {}).get('user', {}).get('role')}")
    status, _ = call("GET", "/api/users", token=user_token)
    check("运维角色仍不能管理用户（403）", status == 403, f"status={status}")

status, _ = call("PATCH", f"/api/users/{admin_id}",
                 {"email": "admin@pcxx.local", "name": "张伟", "role": "viewer"}, token=admin)
check("管理员不能把自己降级（409）", status == 409, f"status={status}")

status, _ = call("DELETE", f"/api/users/{admin_id}", token=admin)
check("管理员不能删除自己（409）", status == 409, f"status={status}")

# ── 五、重置密码 / 改自己密码 ───────────────────────────────
reset_pw = "ResetPass@2026"
status, _ = call("POST", f"/api/users/{user_id}/password", {"password": "abc"}, token=admin)
check("重置密码弱口令被拒（422）", status == 422, f"status={status}")

status, _ = call("POST", f"/api/users/{user_id}/password", {"password": reset_pw}, token=admin)
check("管理员重置密码（200）", status == 200, f"status={status}")

status, _ = login(email, init_pw)
check("旧密码失效（401）", status == 401, f"status={status}")
status, body = login(email, reset_pw)
check("新密码可登录", status == 200, f"status={status}")
user_token = body["accessToken"] if status == 200 else ""

own_pw = "OwnPass@2026"
status, _ = call("POST", "/api/auth/password", {"oldPassword": "wrong", "newPassword": own_pw}, token=user_token)
check("改自己密码时原密码错误被拒", status in (400, 422), f"status={status}")

status, _ = call("POST", "/api/auth/password", {"oldPassword": reset_pw, "newPassword": own_pw}, token=user_token)
check("普通账号可修改自己密码（200）", status == 200, f"status={status}")

status, _ = login(email, reset_pw)
check("改密后旧密码失效（401）", status == 401, f"status={status}")
status, _ = login(email, own_pw)
check("改密后新密码可登录（200）", status == 200, f"status={status}")

status, _ = call("POST", "/api/auth/password", {"oldPassword": "", "newPassword": ""}, token=viewer)
check("改密接口对只读账号开放（非 403）", status != 403, f"status={status}")

# ── 六、删号即时失效 + 审计 ─────────────────────────────────
status, _ = call("DELETE", f"/api/users/{user_id}", token=admin)
check("删除账号（204）", status == 204, f"status={status}")
status, _ = login(email, own_pw)
check("已删账号无法登录（401）", status == 401, f"status={status}")
if user_token:
    status, _ = call("GET", "/api/ping", token=user_token)
    check("已删账号旧令牌立即失效（401）", status == 401, f"status={status}")

status, body = call("GET", "/api/audit?limit=200", token=admin)
actions = json.dumps(body, ensure_ascii=False)
for action in ["user.create", "user.update", "user.password.reset", "user.password.change", "user.delete"]:
    check(f"审计包含 {action}", action in actions)

print()
print(f"{sum(results)}/{len(results)} 通过")
sys.exit(0 if all(results) else 1)

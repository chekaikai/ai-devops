"""主机域冒烟：列表 / 分组 / 探测 / 增删改 / 权限。"""
import json
import sqlite3
import sys
import urllib.error
import urllib.request
import http.cookiejar

BASE = "http://localhost:8081"
DB = "data/platform.db"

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
        with opener.open(req, timeout=120) as resp:
            raw = resp.read()
            return resp.status, json.loads(raw) if raw else None
    except urllib.error.HTTPError as e:
        raw = e.read()
        return e.code, json.loads(raw) if raw else None


def check(name, ok, extra=""):
    print(("PASS " if ok else "FAIL ") + name + ("  " + extra if extra else ""))
    results.append(ok)


def login(email, password):
    status, body = call("POST", "/api/auth/login", {"email": email, "password": password})
    return body["accessToken"] if status == 200 else None


# ── 登录 ────────────────────────────────────────────────────
admin = login("admin@pcxx.local", "Admin@12345")
viewer = login("viewer@pcxx.local", "Viewer@12345")
check("管理员登录", bool(admin))
check("只读账号登录", bool(viewer))

# ── 列表 ────────────────────────────────────────────────────
status, body = call("GET", "/api/hosts", token=admin)
items = body["items"] if body else []
check("主机列表返回 200", status == 200, f"status={status}")
check("列表非空", len(items) > 0, f"count={len(items)}")

if items:
    sample = items[0]
    required = {"id", "name", "ip", "env", "group", "status", "cpuCores", "memMb", "ssh", "metrics"}
    check("返回字段完整", required.issubset(sample.keys()), f"缺少 {required - set(sample.keys())}")
    # 只检查精确的 JSON 键名 "password"；hasPassword 这种标记字段是允许存在的。
    raw = json.dumps(sample)
    check("密码不回传", '"password"' not in raw and '"sshPassword"' not in raw)

print(f"  指标来源={body.get('metricsSource')} mode={body.get('metricsMode')} cached={body.get('cached')}")
with_metrics = [i for i in items if i.get("metrics")]
print(f"  有指标的主机={len(with_metrics)}/{len(items)}")
if with_metrics:
    m = with_metrics[0]
    print(f"  示例 {m['name']}: cpu={m['metrics']['cpuPct']}% mem={m['metrics']['memPct']}% "
          f"disk={m['metrics']['diskPct']}% load={m['metrics']['load1']}")

# ── 分组 ────────────────────────────────────────────────────
status, body = call("GET", "/api/hosts/groups", token=admin)
check("分组列表", status == 200 and isinstance(body.get("groups"), list), f"groups={body.get('groups') if body else None}")

# ── 探测真实主机 ────────────────────────────────────────────
target = next((i for i in items if i["ip"].startswith("10.211.")), None)
if target:
    status, body = call("GET", f"/api/hosts/{target['id']}/probe", token=admin)
    ok = status == 200
    check("连通性探测返回 200", ok, f"status={status}")
    if ok:
        print(f"  目标 {target['name']} ({target['ip']}): "
              f"ssh可达={body['sshPort']['reachable']} "
              f"远端主机名={body.get('remoteHostname')} "
              f"ssh错误={body.get('sshError')}")
        check("SSH 可达或错误信息明确", bool(body["sshPort"]["reachable"] or body.get("sshError")))
else:
    check("找到 10.211.x 网段主机", False)

# ── 增删改 ──────────────────────────────────────────────────
new_host = {
    "name": "smoke-go-01", "ip": "10.211.55.99", "env": "test", "group": "smoke",
    "os": "Ubuntu 22.04", "cpuCores": 4, "memMb": 8192, "agentVersion": "node_exporter 1.7.0",
    "status": "online", "sshUser": "root", "sshPassword": "TempP@ss123", "sshPort": 22,
}
status, body = call("POST", "/api/hosts", new_host, token=admin)
check("新增主机 201", status == 201, f"status={status}")
created_id = body.get("id") if status == 201 else None

if created_id:
    check("新增后凭据标记为已配置", body["ssh"]["hasPassword"] is True)

    # 重名冲突
    status, _ = call("POST", "/api/hosts", new_host, token=admin)
    check("重名返回 409", status == 409, f"status={status}")

    # 重 IP 冲突
    dup_ip = dict(new_host, name="smoke-go-02")
    status, _ = call("POST", "/api/hosts", dup_ip, token=admin)
    check("重 IP 返回 409", status == 409, f"status={status}")

    # 非法 IP
    bad = dict(new_host, name="smoke-go-03", ip="300.1.1.1")
    status, _ = call("POST", "/api/hosts", bad, token=admin)
    check("非法 IP 返回 422", status == 422, f"status={status}")

    # PATCH 改名
    status, body = call("PATCH", f"/api/hosts/{created_id}", {"name": "smoke-go-renamed"}, token=admin)
    check("PATCH 改名成功", status == 200 and body["name"] == "smoke-go-renamed", f"status={status}")

    # 密码留空 = 不修改
    status, body = call("PATCH", f"/api/hosts/{created_id}", {"sshPassword": ""}, token=admin)
    still = body["ssh"]["hasPassword"] if status == 200 else False
    check("密码留空不覆盖", status == 200 and still is True, f"status={status} hasPassword={still}")

    # 只读账号不能写
    status, _ = call("PATCH", f"/api/hosts/{created_id}", {"os": "x"}, token=viewer)
    check("viewer 修改返回 403", status == 403, f"status={status}")

    # 删除
    status, _ = call("DELETE", f"/api/hosts/{created_id}", token=admin)
    check("删除返回 204", status == 204, f"status={status}")

# ── 数据库层面确认密码已加密 ────────────────────────────────
conn = sqlite3.connect(DB)
rows = conn.execute("SELECT name, ssh_password FROM hosts WHERE ssh_password <> ''").fetchall()
print(f"  库中非空密码行={len(rows)}")
all_encrypted = all(v.startswith("enc:v1:") for _, v in rows) if rows else True
check("数据库中的密码全部为密文", all_encrypted)
check("库中无明文残留", all("TempP@ss123" not in v for _, v in rows))
conn.close()

print()
print(f"{sum(results)}/{len(results)} 通过")
sys.exit(0 if all(results) else 1)

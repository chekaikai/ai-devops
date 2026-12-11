"""双栈发布目标（K8s / 虚拟机）冒烟测试。

验证三件关键的事：
1. 同一条 5 阶段流水线可以按目标类型换动作，且目标配置能持久化回读；
2. 默认「预演」不触碰任何真实目标，日志明确标注，不拿模拟日志冒充真实发布；
3. 勾选「真实执行」后会真的去连目标，连不上就明确失败，而不是静默成功。
"""
import http.cookiejar
import json
import sys
import time
import urllib.error
import urllib.request

BASE = "http://localhost:8081"
opener = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()))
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
    results.append(ok)


def login(email, password):
    status, body = call("POST", "/api/auth/login", {"account": email, "password": password})
    if status != 200:
        print("登录失败", email, status, body)
        sys.exit(1)
    return body["accessToken"]


def wait_terminal(rid, token, timeout=45):
    deadline = time.time() + timeout
    while time.time() < deadline:
        status, body = call("GET", f"/api/releases/{rid}", token=token)
        rel = (body or {}).get("release", {})
        if rel.get("status") in ("success", "failed", "cancelled", "rejected"):
            return rel
        time.sleep(0.4)
    return {}


def approve(rid, token):
    status, body = call("GET", "/api/approvals?status=pending", token=token)
    entry = next((x for x in (body or {}).get("items", []) if x["releaseId"] == rid), None)
    if not entry:
        return 0, None
    return call("POST", f"/api/approvals/{entry['id']}/approve", {"comment": "双栈发布冒烟"}, token=token)


operator = login("operator@pcxx.local", "Ops@12345")
approver = login("approver@pcxx.local", "Approver@12345")
admin = login("admin@pcxx.local", "Admin@12345")

status, body = call("GET", "/api/services", token=operator)
services = (body or {}).get("items", [])
check("服务目录可读", status == 200 and len(services) > 0, f"services={len(services)}")

# 同一服务同一环境不允许并行发布单。其它冒烟脚本可能刚留下还在执行的单，
# 因此挑一个当前没有活跃单的组合，让本脚本能独立重复运行。
status, list_body = call("GET", "/api/releases?limit=200", token=operator)
active = {
    (x.get("serviceId"), x.get("env"))
    for x in (list_body or {}).get("items", [])
    if x.get("status") in ("pending_approval", "approved", "deploying")
}
svc, env = None, ""
for candidate in services:
    for t in candidate.get("targets", []):
        if (candidate["id"], t["env"]) not in active:
            svc, env = candidate, t["env"]
            break
    if svc:
        break
check("存在空闲的服务/环境组合", svc is not None, f"active={len(active)}")
if not svc:
    sys.exit(1)
print(f"  使用服务 {svc['key']} / 环境 {env}")

status, host_body = call("GET", "/api/hosts", token=operator)
hosts = (host_body or {}).get("items", [])
check("纳管主机列表可读", status == 200, f"hosts={len(hosts)}")
host_id = hosts[0]["id"] if hosts else ""

base = {"serviceId": svc["id"], "env": env, "branch": "master"}


def version(suffix):
    return "v8." + str(int(time.time()) % 10000) + "." + suffix


# ── 目标参数校验 ─────────────────────────────────────────────
status, _ = call("POST", "/api/releases", {
    **base, "version": version("1"), "target": {"type": "serverless"},
}, token=operator)
check("未知目标类型被拒（422）", status == 422, f"status={status}")

status, _ = call("POST", "/api/releases", {
    **base, "version": version("2"), "target": {"type": "k8s", "clusterId": "c1"},
}, token=operator)
check("K8s 目标缺命名空间/Deployment 被拒（422）", status == 422, f"status={status}")

status, body = call("GET", "/api/k8s/clusters/no-such-cluster/options", token=operator)
check("不存在集群的目标选项返回 404", status == 404, f"status={status}")

# ── 旧客户端兼容：不带 target 仍可提单，且默认预演 ──────────
status, body = call("POST", "/api/releases", {**base, "version": version("3")}, token=operator)
legacy = (body or {}).get("release", {})
check("旧客户端不带 target 仍可创建（201）", status == 201, f"status={status}")
check("默认目标为虚拟机", legacy.get("targetType") == "vm", str(legacy.get("targetType")))
check("默认开启预演", legacy.get("dryRun") is True, str(legacy.get("dryRun")))
check("默认仍为 5 阶段", len(legacy.get("steps", [])) == 5, str(len(legacy.get("steps", []))))
check("默认阶段名为虚拟机流水线", legacy.get("steps", [{}])[2].get("name") == "下发制品与配置",
      str([s.get("name") for s in legacy.get("steps", [])]))
if legacy.get("id"):
    call("POST", f"/api/releases/{legacy['id']}/cancel", {}, token=operator)

# ── K8s 预演 ────────────────────────────────────────────────
k8s_target = {
    "type": "k8s",
    "clusterId": "smoke-cluster",
    "namespace": "prod",
    "deployment": svc["key"],
    "container": "app",
    "imageRepo": "registry.example.com/team/app",
}
k8s_version = version("4")
status, body = call("POST", "/api/releases", {
    **base, "version": k8s_version, "target": k8s_target, "dryRun": True,
}, token=operator)
k8s_rel = (body or {}).get("release", {})
check("K8s 目标发布单创建（201）", status == 201, f"status={status}")
check("K8s 目标类型已记录", k8s_rel.get("targetType") == "k8s", str(k8s_rel.get("targetType")))
check("K8s 目标配置完整回读", k8s_rel.get("target", {}).get("deployment") == svc["key"],
      str(k8s_rel.get("target")))
check("镜像按仓库与版本拼接", k8s_rel.get("image") == f"registry.example.com/team/app:{k8s_version}",
      str(k8s_rel.get("image")))
check("K8s 阶段名正确", k8s_rel.get("steps", [{}])[2].get("name") == "更新 K8s 工作负载",
      str([s.get("name") for s in k8s_rel.get("steps", [])]))
check("K8s 预演标记正确", k8s_rel.get("dryRun") is True)

if k8s_rel.get("id"):
    st, _ = approve(k8s_rel["id"], approver)
    check("K8s 发布单审批通过", st == 200, f"status={st}")
    done = wait_terminal(k8s_rel["id"], operator)
    check("K8s 预演发布成功", done.get("status") == "success", str(done.get("status")))
    steps = done.get("steps", [])
    check("K8s 5 阶段全部成功", len(steps) == 5 and all(s["status"] == "success" for s in steps),
          str([s.get("status") for s in steps]))
    logs = "\n".join(s.get("detail", "") for s in steps)
    check("K8s 日志标注预演", "[预演]" in logs)
    check("K8s 日志声明未调用 API", "未调用 K8s API" in logs)
    check("K8s 日志含目标镜像", k8s_rel.get("image", "NOT_FOUND") in logs)
    check("K8s 日志含目标坐标", "namespace=prod" in logs and svc["key"] in logs)

# ── 虚拟机预演（使用真实纳管主机 ID，但不建立 SSH 连接）─────
vm_target = {
    "type": "vm",
    "hostIds": [host_id] if host_id else [],
    "deployCmd": "echo deploy {{image}} {{service}} {{env}}",
    "restartCmd": "sudo systemctl restart {{service}}",
    "healthUrl": "http://127.0.0.1:8080/healthz",
}
vm_version = version("5")
status, body = call("POST", "/api/releases", {
    **base, "version": vm_version, "target": vm_target, "dryRun": True,
}, token=operator)
vm_rel = (body or {}).get("release", {})
check("虚拟机目标发布单创建（201）", status == 201, f"status={status}")
check("虚拟机目标类型已记录", vm_rel.get("targetType") == "vm", str(vm_rel.get("targetType")))
check("主机 ID 已持久化", vm_rel.get("target", {}).get("hostIds") == ([host_id] if host_id else []),
      str(vm_rel.get("target", {}).get("hostIds")))
check("虚拟机阶段名正确", vm_rel.get("steps", [{}])[2].get("name") == "下发制品与配置",
      str([s.get("name") for s in vm_rel.get("steps", [])]))

if vm_rel.get("id"):
    st, _ = approve(vm_rel["id"], approver)
    check("虚拟机发布单审批通过", st == 200, f"status={st}")
    done = wait_terminal(vm_rel["id"], operator)
    check("虚拟机预演发布成功", done.get("status") == "success", str(done.get("status")))
    logs = "\n".join(s.get("detail", "") for s in done.get("steps", []))
    check("虚拟机日志标注预演", "[预演]" in logs)
    check("虚拟机日志声明未连 SSH", "未建立 SSH 连接" in logs)
    check("部署命令占位符已渲染", f"deploy harbor.pcxx.internal/{svc['key']}:{vm_version}" in logs,
          logs[-300:])
    check("虚拟机日志含健康地址", "healthz" in logs)

# ── 真实执行必须真的连目标，连不上就失败 ────────────────────
real_target = {
    "type": "k8s",
    "clusterId": "definitely-not-configured",
    "namespace": "prod",
    "deployment": svc["key"],
}
status, body = call("POST", "/api/releases", {
    **base, "version": version("6"), "target": real_target, "dryRun": False,
}, token=operator)
real_rel = (body or {}).get("release", {})
check("真实执行发布单创建（201）", status == 201, f"status={status}")
check("真实执行标记已记录", real_rel.get("dryRun") is False, str(real_rel.get("dryRun")))
if real_rel.get("id"):
    st, _ = approve(real_rel["id"], approver)
    check("真实执行发布单审批通过", st == 200, f"status={st}")
    done = wait_terminal(real_rel["id"], operator)
    check("目标不可达时发布明确失败", done.get("status") == "failed", str(done.get("status")))
    reason = done.get("failureReason") or ""
    check("失败原因包含连接集群信息", "集群" in reason or "连接" in reason, reason[:160])
    logs = "\n".join(s.get("detail", "") for s in done.get("steps", []))
    check("真实执行日志标注真实执行", "[真实执行]" in logs, logs[-200:])
    check("真实执行未伪造成功", "未调用 K8s API" not in logs)

# ── 列表接口也带目标信息 ────────────────────────────────────
status, body = call("GET", "/api/releases?limit=10", token=admin)
items = (body or {}).get("items", [])
check("列表接口返回目标字段", status == 200 and all("targetType" in x and "dryRun" in x for x in items),
      f"items={len(items)}")

print(f"\n结果：{sum(results)}/{len(results)} 通过")
sys.exit(0 if all(results) else 1)

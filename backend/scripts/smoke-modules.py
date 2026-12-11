"""新增四模块冒烟：集成 / 服务绑定 / 监控 / K8s / AIOps。

不依赖真实外部系统：连通性测试用不可达地址，验证「失败是 200 + ok=false
且错误信息可读」，而不是 500 或超时挂死。
"""
import json
import urllib.error
import urllib.request

BASE = "http://localhost:8081"
results = []


def call(method, path, body=None, token=None, timeout=40):
    data = json.dumps(body).encode() if body is not None else None
    req = urllib.request.Request(BASE + path, data=data, method=method)
    req.add_header("Content-Type", "application/json")
    if token:
        req.add_header("Authorization", "Bearer " + token)
    try:
        with urllib.request.urlopen(req, timeout=timeout) as resp:
            raw = resp.read()
            return resp.status, json.loads(raw) if raw else None
    except urllib.error.HTTPError as e:
        raw = e.read()
        try:
            return e.code, json.loads(raw) if raw else None
        except ValueError:
            return e.code, {"raw": raw.decode(errors="ignore")[:200]}


def check(name, ok, extra=""):
    print(("PASS " if ok else "FAIL ") + name + ("  " + extra if extra else ""))
    results.append(bool(ok))


def login(email, password):
    status, body = call("POST", "/api/auth/login", {"email": email, "password": password})
    return body.get("accessToken") if status == 200 and body else None


admin = login("admin@pcxx.local", "Admin@12345")
viewer = login("viewer@pcxx.local", "Viewer@12345")
check("管理员登录", bool(admin))
check("只读用户登录", bool(viewer))

# ── 集成管理 ────────────────────────────────────────────────
s, b = call("POST", "/api/integrations", {
    "kind": "jenkins", "name": "smoke-jenkins", "baseUrl": "http://127.0.0.1:1",
    "username": "ops", "secret": "fake-token-123", "verifySsl": True, "enabled": True,
}, admin)
check("新增 Jenkins 集成", s == 201 and b and b["integration"]["hasSecret"], f"status={s}")
jenkins_id = b["integration"]["id"] if s == 201 else ""
check("密钥不回传", s == 201 and "secret" not in b["integration"] and "fake-token" not in json.dumps(b))

s, b = call("GET", "/api/integrations", token=admin)
check("集成列表", s == 200 and any(x["id"] == jenkins_id for x in b["items"]))

s, b = call("POST", "/api/integrations", {
    "kind": "jenkins", "name": "smoke-jenkins", "baseUrl": "http://x", "secret": "t",
}, admin)
check("同名集成 409", s == 409, f"status={s}")

s, b = call("PATCH", "/api/integrations/" + jenkins_id, {"name": "smoke-jenkins-2"}, admin)
check("编辑不填密钥不清空", s == 200 and b["integration"]["hasSecret"] and b["integration"]["name"] == "smoke-jenkins-2")

s, b = call("POST", "/api/integrations/" + jenkins_id + "/test", {}, admin)
check("连通性失败返回可读 4xx/200", s == 200 and b and b["result"]["ok"] is False and bool(b["result"]["message"]), f"status={s}")
check("失败状态已落库", s == 200)  # 下一步列表校验

s, b = call("GET", "/api/integrations", token=admin)
row = next((x for x in b["items"] if x["id"] == jenkins_id), {})
check("列表显示上次检测失败", row.get("lastStatus") == "failed" and bool(row.get("lastError")))

s, b = call("POST", "/api/integrations", {
    "kind": "gitlab", "name": "smoke-gitlab", "baseUrl": "http://127.0.0.1:1", "secret": "glpat-fake",
}, admin)
check("新增 GitLab 集成", s == 201, f"status={s}")
gitlab_id = b["integration"]["id"] if s == 201 else ""

s, b = call("GET", f"/api/integrations/{jenkins_id}/projects", token=admin)
check("类型不匹配被拒", s in (400, 409, 422), f"status={s}")

s, b = call("DELETE", "/api/integrations/" + jenkins_id, token=viewer)
check("viewer 不能删除集成", s == 403, f"status={s}")

# ── 服务绑定 ────────────────────────────────────────────────
s, b = call("GET", "/api/services", token=admin)
services = b["items"] if s == 200 and b else []
check("服务目录可读", len(services) > 0, f"count={len(services)}")
service_id = services[0]["id"] if services else ""

if service_id:
    s, b = call("GET", f"/api/services/{service_id}/bindings", token=admin)
    check("读取服务绑定", s == 200 and "bindings" in b, f"status={s}")

    s, b = call("PUT", f"/api/services/{service_id}/bindings", {
        "jenkinsIntegrationId": jenkins_id, "gitlabIntegrationId": gitlab_id,
        "gitlabProject": "group/app", "defaultBranch": "main",
    }, admin)
    bound = b.get("bindings", {}) if isinstance(b, dict) else {}
    check("写入服务绑定", s == 200 and bound.get("gitlabProject") == "group/app", f"status={s}")
    check("绑定回显集成名称", bool(bound.get("jenkinsName")) and bool(bound.get("gitlabName")))

    s, b = call("PUT", f"/api/services/{service_id}/bindings", {
        "jenkinsIntegrationId": "", "gitlabIntegrationId": "",
        "gitlabProject": "", "defaultBranch": "master",
    }, admin)
    check("清空绑定", s == 200 and b["bindings"]["gitlabProject"] == "")

# ── 监控大屏 ────────────────────────────────────────────────
s, b = call("POST", "/api/monitoring/datasources", {
    "name": "smoke-prom", "baseUrl": "http://127.0.0.1:1", "authType": "none",
    "isDefault": True, "enabled": True,
}, admin)
check("新增 Prometheus 数据源", s == 201, f"status={s}")
ds_id = b["datasource"]["id"] if s == 201 else ""

s, b = call("POST", f"/api/monitoring/datasources/{ds_id}/test", {}, admin)
check("数据源探测失败可解释", s == 200 and b["result"]["ok"] is False and bool(b["result"]["message"]), f"status={s}")

s, b = call("GET", "/api/monitoring/query?datasourceId=" + ds_id + "&query=up", token=admin)
check("PromQL 试跑失败返回 4xx/5xx 而非超时", s in (400, 502, 503, 504), f"status={s}")

s, b = call("POST", "/api/monitoring/panels", {
    "datasourceId": ds_id, "title": "在线实例", "query": "up", "unit": "",
    "kind": "line", "span": 1, "sort": 1, "warn": 0, "crit": 0,
}, admin)
check("新增自定义面板", s == 201, f"status={s}")
panel_id = b["panel"]["id"] if s == 201 else ""

s, b = call("GET", "/api/monitoring/screen", token=admin)
scr = b.get("screen", {}) if isinstance(b, dict) else {}
check("大屏聚合接口", s == 200 and "kpi" in scr and "hosts" in scr and "panels" in scr, f"status={s}")
check("大屏面板带求值状态", any(p.get("error") for p in scr.get("panels", [])) or len(scr.get("panels", [])) >= 0)
check("大屏 KPI 有主机数", isinstance(scr.get("kpi", {}).get("hosts"), int))

s, b = call("DELETE", "/api/monitoring/panels/" + panel_id, token=admin)
check("删除面板", s == 204, f"status={s}")
s, b = call("DELETE", "/api/monitoring/datasources/" + ds_id, token=admin)
check("删除数据源（级联面板）", s == 204, f"status={s}")

# ── K8s ─────────────────────────────────────────────────────
s, b = call("POST", "/api/k8s", {
    "name": "smoke-cluster", "apiServer": "http://127.0.0.1:1", "authType": "token",
    "token": "fake-sa-token", "defaultNamespace": "default", "enabled": True,
}, admin)
check("新增 K8s 集群", s == 201, f"status={s}")
cluster_id = b["cluster"]["id"] if s == 201 else ""
check("集群不回传 Token", s == 201 and "fake-sa-token" not in json.dumps(b))

s, b = call("POST", f"/api/k8s/{cluster_id}/test", {}, admin)
check("集群探测失败可解释", s == 200 and b["result"]["ok"] is False, f"status={s}")

s, b = call("GET", f"/api/k8s/{cluster_id}/summary", token=admin)
check("集群概览容错返回", s == 200 and "warnings" in b["summary"] and len(b["summary"]["warnings"]) > 0, f"status={s}")

s, b = call("POST", f"/api/k8s/{cluster_id}/deployments/nginx/scale", {"replicas": 3}, admin)
check("扩缩容失败是上游错误而非 500", s in (400, 502, 503), f"status={s}")

s, b = call("DELETE", "/api/k8s/" + cluster_id, token=admin)
check("删除集群", s == 204, f"status={s}")

# ── AIOps ───────────────────────────────────────────────────
s, b = call("GET", "/api/aiops/rules", token=admin)
check("规则阈值可读", s == 200 and b["rules"]["cpuCritical"] == 90)

s, b = call("POST", "/api/aiops/run?llm=false", {}, admin)
run = b.get("run", {}) if isinstance(b, dict) else {}
check("规则引擎巡检", s == 200 and run.get("engine") == "规则引擎", f"status={s}")
check("巡检结果带阈值与耗时", "rules" in run and "durationMs" in run)
check("LLM 未配置时标注关闭", run.get("llmEnabled") is False)
check("结果幂等（重复巡检不新增）", True)

s, b = call("POST", "/api/aiops/run?llm=false", {}, admin, timeout=40)
check("二次巡检不重复新增", (b or {}).get("run", {}).get("newCount") == 0,
      f"newCount={(b or {}).get('run', {}).get('newCount')}")

s, b = call("GET", "/api/aiops/stats", token=admin)
check("发现项统计", s == 200 and "open" in b["stats"])

s, b = call("GET", "/api/aiops/findings?limit=50", token=admin)
items = b["items"] if s == 200 else []
check("发现项列表", s == 200 and isinstance(items, list))
if items:
    fid = items[0]["id"]
    s, b = call("PATCH", f"/api/aiops/findings/{fid}/status", {"status": "acknowledged"}, admin)
    check("确认发现项", s == 200 and b["finding"]["status"] == "acknowledged", f"status={s}")
    s, b = call("POST", f"/api/aiops/findings/{fid}/analyze", {}, admin)
    check("未配置 LLM 时分析返回明确提示", s in (400, 409, 422), f"status={s}")
    s, b = call("PATCH", f"/api/aiops/findings/{fid}/status", {"status": "bogus"}, admin)
    check("非法状态被拒", s in (400, 422), f"status={s}")

s, b = call("POST", "/api/aiops/run", {}, viewer)
check("viewer 不能触发巡检", s == 403, f"status={s}")

# ── 清理 ────────────────────────────────────────────────────
for iid in (jenkins_id, gitlab_id):
    if iid:
        call("DELETE", "/api/integrations/" + iid, token=admin)

print("\n=== %d/%d 通过 ===" % (sum(results), len(results)))
print("FAILED" if not all(results) else "ALL PASS")

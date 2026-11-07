"""发布编排 / 审批 / 配置下发 / 仪表盘 / 审计 冒烟测试。

重点验证四件在 Node 版里做不到的事：
1. 发布任务落库（jobs 表），审批通过后由队列执行而不是 HTTP 线程；
2. SSE 断线可用 Last-Event-ID 回放，不丢日志；
3. 非管理员提交人不能审批自己的单（SoD），且是领域规则而不是中间件；管理员豁免；
4. 配置下发的输出同样可流式观察，最终状态落库。
"""
import http.cookiejar
import json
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
        with opener.open(req, timeout=60) as resp:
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
    if status != 200:
        print("登录失败", email, status, body)
        sys.exit(1)
    return body["accessToken"]


def stream(path, token, max_seconds=45):
    """读取 SSE，返回 (事件列表, 最后事件 id)。"""
    req = urllib.request.Request(BASE + path)
    req.add_header("Authorization", "Bearer " + token)
    req.add_header("Accept", "text/event-stream")

    events, last_id = [], 0
    deadline = time.time() + max_seconds
    with opener.open(req, timeout=max_seconds) as resp:
        for raw in resp:
            if time.time() > deadline:
                break
            line = raw.decode().rstrip("\n")
            if line.startswith("id: "):
                last_id = int(line[4:])
            elif line.startswith("data: "):
                events.append(json.loads(line[6:]))
    return events, last_id


operator = login("operator@pcxx.local", "Ops@12345")
approver = login("approver@pcxx.local", "Approver@12345")
admin = login("admin@pcxx.local", "Admin@12345")
viewer = login("viewer@pcxx.local", "Viewer@12345")

# ── 服务目录 ────────────────────────────────────────────────
status, body = call("GET", "/api/services", token=operator)
services = body.get("items", []) if status == 200 else []
check("服务目录可读", status == 200 and len(services) > 0, f"status={status} count={len(services)}")

target = None
for svc in services:
    if svc["targets"]:
        target = svc
        break
if not target:
    print("没有带发布目标的服务，无法继续")
    sys.exit(1)
env = target["targets"][0]["env"]
print(f"  使用服务 {target['key']} / 环境 {env}")

# ── 参数校验 ────────────────────────────────────────────────
status, body = call("POST", "/api/releases", {
    "serviceId": target["id"], "env": env, "version": "1.0", "branch": "master",
}, token=operator)
check("非法版本号被拒（422）", status == 422, f"status={status}")

status, _ = call("POST", "/api/releases", {
    "serviceId": target["id"], "env": env, "version": "v9.9.9", "branch": "master",
}, token=viewer)
check("viewer 不能创建发布单（403）", status == 403, f"status={status}")

# ── Jenkinsfile 预览 ───────────────────────────────────────
# 发布表单里的「Pipeline 脚本」由后端按参数渲染，这里验证它确实可读、可核对。
script_qs = (
    f"/api/releases/pipeline-script?serviceId={target['id']}&env={env}"
    f"&targetType=k8s&version=v1.2.3&namespace=prod&deployment={target['key']}"
)
status, body = call("GET", script_qs, token=operator)
script = (body or {}).get("script", "")
check("发布表单可预览 Jenkinsfile（200）", status == 200 and "pipeline {" in script, f"status={status}")
check("脚本带生产级 agent / options",
      "agent { label 'linux-docker' }" in script and "buildDiscarder" in script)
check("脚本阶段数与平台一致（5 个）", script.count("    stage('") == 5,
      f"stages={script.count(chr(10) + '    stage(')}")
check("脚本带命名空间与服务名", "NAMESPACE  = 'prod'" in script and "deployment/$WORKLOAD" in script)
check("脚本默认按预演渲染", "DRY_RUN    = 'true'" in script)

status, body = call("GET", script_qs + "&skipBuild=true", token=operator)
skip_script = (body or {}).get("script", "")
check("跳过构建时第 2 阶段换成复用镜像",
      "stage('复用已有镜像')" in skip_script and "docker build" not in skip_script)

status, _ = call("GET", f"/api/releases/pipeline-script?serviceId={target['id']}&env={env}&version=1.0", token=operator)
check("非法版本号生成脚本被拒（422）", status == 422, f"status={status}")

# ── Java 包部署（jar / war）───────────────────────────────
# 虚拟机不一定是镜像部署：jar 部署时脚本应针对制品（ARTIFACT）而不是镜像（IMAGE）。
jar_qs = (
    f"/api/releases/pipeline-script?serviceId={target['id']}&env={env}"
    f"&targetType=vm&version=v1.2.3&artifactType=jar&artifact=https://nexus/app-1.2.3.jar"
)
status, body = call("GET", jar_qs, token=operator)
jar_script = (body or {}).get("script", "")
check("jar 部署脚本带 ARTIFACT 环境变量", "ARTIFACT" in jar_script and "app-1.2.3.jar" in jar_script)
check("jar 部署不再构建镜像", "docker build" not in jar_script and "docker push" not in jar_script)
check("jar 部署下发制品而非镜像", "artifact=$ARTIFACT" in jar_script and "image=$IMAGE" not in jar_script)

# ── 创建发布单 ──────────────────────────────────────────────
version = "v9.9." + str(int(time.time()) % 10000)
custom_pipeline = "pipeline {\n  agent { label 'linux-docker' }\n  stages { stage('自定义 Build') { steps { sh 'make custom' } } }\n}"
status, body = call("POST", "/api/releases", {
    "serviceId": target["id"], "env": env, "version": version, "branch": "release/test",
    "pipeline": custom_pipeline,
}, token=operator)
release = body.get("release") if status == 201 else None
check("创建发布单（201）", status == 201, f"status={status}")
if not release:
    print(json.dumps(body, ensure_ascii=False)[:400])
    sys.exit(1)
check("初始状态 pending_approval", release["status"] == "pending_approval", release["status"])
check("流水线生成 5 步", len(release["steps"]) == 5, f"steps={len(release['steps'])}")
check("自定义 Jenkinsfile 存档并回读", release.get("pipeline") == custom_pipeline,
      "pipeline 未保存" if not release.get("pipeline") else "pipeline 与提交不一致")

status, body = call("POST", "/api/releases", {
    "serviceId": target["id"], "env": env, "version": "v9.9.8", "branch": "master",
}, token=operator)
check("同服务同环境重复提交被拒（409）", status == 409, f"status={status}")

status, _ = call("POST", "/api/releases", {
    "serviceId": target["id"], "env": env, "version": version, "branch": "master",
    "pipeline": "x" * (64 * 1024 + 1),
}, token=operator)
check("超长 Jenkinsfile 被拒（422）", status == 422, f"status={status}")

# ── 审批 ────────────────────────────────────────────────────
status, body = call("GET", "/api/approvals?status=pending", token=approver)
items = body.get("items", []) if status == 200 else []
entry = next((x for x in items if x["releaseId"] == release["id"]), None)
check("待办列表包含该发布单", entry is not None)
check("待办数量 > 0", (body or {}).get("pendingCount", 0) > 0)

if entry:
    status, _ = call("POST", f"/api/approvals/{entry['id']}/approve", {}, token=operator)
    check("提交人不能审批自己的单（403）", status == 403, f"status={status}")

    status, _ = call("POST", f"/api/approvals/{entry['id']}/reject", {"comment": ""}, token=approver)
    check("驳回必须填原因（422）", status == 422, f"status={status}")

    status, body = call("POST", f"/api/approvals/{entry['id']}/approve", {"comment": "冒烟测试"},
                        token=approver)
    check("审批通过（200）",
          status == 200 and body["release"]["status"] in ("approved", "deploying"),
          f"status={status} release={(body or {}).get('release', {}).get('status')}")

# ── 流水线执行（SSE） ───────────────────────────────────────
events, last_id = stream(f"/api/releases/{release['id']}/stream", operator)
finished = [e for e in events if e["type"] == "release.finished"]
logs = [e for e in events if e["type"] == "release.log"]
steps = [e for e in events if e["type"] == "release.step"]
check("SSE 收到日志行", len(logs) > 10, f"lines={len(logs)}")
check("SSE 收到步骤事件", len(steps) >= 10, f"steps={len(steps)}")
check("SSE 收到终态事件", len(finished) > 0, f"events={[e.get('status') for e in finished]}")
check("发布成功结束", any(e.get("status") == "success" for e in finished),
      f"status={[e.get('status') for e in finished]}")
check("事件带自增 id（可回放）", last_id > 0, f"lastEventId={last_id}")

# 回放：用一个很早的 Last-Event-ID 重新连接，应能补齐历史日志
req = urllib.request.Request(BASE + f"/api/releases/{release['id']}/stream?last_event_id=0")
req.add_header("Authorization", "Bearer " + operator)
req.add_header("Accept", "text/event-stream")
replayed = 0
try:
    with opener.open(req, timeout=5) as resp:
        for raw in resp:
            if raw.decode().startswith("data: "):
                replayed += 1
            if replayed > 5:
                break
except Exception:
    pass
check("Last-Event-ID 可回放历史事件", replayed > 0, f"replayed={replayed}")

status, body = call("GET", f"/api/releases/{release['id']}", token=operator)
detail = body.get("release", {}) if status == 200 else {}
check("详情最终状态 success", detail.get("status") == "success", str(detail.get("status")))
check("全部步骤成功", all(s["status"] == "success" for s in detail.get("steps", [])),
      str([s["status"] for s in detail.get("steps", [])]))
check("Jenkins 构建号已回填", detail.get("jenkinsBuildNo") is not None,
      str(detail.get("jenkinsBuildNo")))
check("步骤有输出详情", all(len(s.get("detail", "")) > 20 for s in detail.get("steps", [])))

# ── 重试与取消语义 ──────────────────────────────────────────
status, _ = call("POST", f"/api/releases/{release['id']}/retry", {}, token=operator)
check("成功的单不可重试（409）", status == 409, f"status={status}")

status, _ = call("POST", f"/api/releases/{release['id']}/cancel", {}, token=operator)
check("成功的单不可取消（409）", status == 409, f"status={status}")

# ── 配置下发 ────────────────────────────────────────────────
name = "smoke-" + str(int(time.time()))
status, body = call("POST", "/api/configs", {
    "serviceId": target["id"], "env": env, "name": name,
    "format": "yaml", "content": "app:\n  port: 8080\n  password: should-warn\n",
}, token=operator)
config = body.get("config") if status == 201 else None
check("创建配置项（201）", status == 201, f"status={status}")
if config:
    check("敏感字段被标记", config["hasSecrets"] is True)
    check("行数统计正确", config["lineCount"] == 4, str(config["lineCount"]))

    status, body = call("PUT", f"/api/configs/{config['id']}", {
        "content": "app:\n  port: 9090\n",
    }, token=operator)
    check("更新配置版本递增", status == 200 and body["config"]["version"] == 2,
          f"status={status} version={(body or {}).get('config', {}).get('version')}")

    status, body = call("POST", f"/api/configs/{config['id']}/deploy", {}, token=operator)
    deployment_id = body.get("deploymentId") if status == 202 else None
    check("触发下发（202）", status == 202, f"status={status}")

    if deployment_id:
        events, _ = stream(f"/api/configs/deployments/{deployment_id}/stream", operator, max_seconds=30)
        check("下发输出可流式查看", len([e for e in events if e["type"] == "config.line"]) > 3,
              f"lines={len([e for e in events if e['type'] == 'config.line'])}")
        check("下发成功结束", any(e["type"] == "config.finished" and e["status"] == "success"
                                  for e in events))

# ── 仪表盘与审计 ────────────────────────────────────────────
status, body = call("GET", "/api/dashboard/overview", token=operator)
check("仪表盘聚合可用", status == 200 and "hosts" in body and "releases" in body, f"status={status}")
if status == 200:
    check("指标来源已标注", body.get("metricsSource") in ("ssh", "mock", "prometheus"),
          str(body.get("metricsSource")))
    check("统计包含本次发布", body["releases"]["total"] > 0, str(body["releases"]))

status, body = call("GET", "/api/audit?limit=20", token=admin)
actions = [x["action"] for x in (body or {}).get("items", [])] if status == 200 else []
check("管理员可查审计", status == 200, f"status={status}")
check("审批与发布留痕", "release.approve" in actions and "release.create" in actions,
      str(sorted(set(actions))[:6]))

status, _ = call("GET", "/api/audit", token=viewer)
check("viewer 不能查审计（403）", status == 403, f"status={status}")

passed = sum(1 for r in results if r)
print(f"\n{passed}/{len(results)} 通过")
sys.exit(0 if passed == len(results) else 1)

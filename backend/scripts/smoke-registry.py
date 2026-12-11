"""镜像仓库管理 + 一键重新发布 冒烟测试。

覆盖两条主链路：
1. 镜像仓库：演示数据明确标记、凭据加密落库、连通性测试的错误路径、
   镜像/tag 浏览、默认仓库切换、权限隔离；
2. 一键重新发布：复用历史发布单配置、跳过构建与审批直接入队、
   流水线第 2 步换成「复用已有镜像」、状态冲突与审计留痕。

所有真实仓库都用不可达地址，只验证「连不上会明确失败」，
不会连接任何外部系统，也不会修改真实 K8s / 虚拟机工作负载。
"""
import http.cookiejar
import json
import os
import sqlite3
import sys
import time
import urllib.error
import urllib.request

BASE = "http://localhost:8081"
ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
DB = os.path.join(ROOT, "data", "platform.db")
opener = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()))
results = []


def call(method, path, body=None, token=None, timeout=30):
    data = json.dumps(body).encode() if body is not None else None
    req = urllib.request.Request(BASE + path, data=data, method=method)
    req.add_header("Content-Type", "application/json")
    if token:
        req.add_header("Authorization", "Bearer " + token)
    try:
        with opener.open(req, timeout=timeout) as resp:
            raw = resp.read()
            return resp.status, json.loads(raw) if raw else None
    except urllib.error.HTTPError as e:
        raw = e.read()
        return e.code, json.loads(raw) if raw else None
    except urllib.error.URLError as e:
        return 0, {"error": {"message": str(e)}}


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


def db_query(sql, args=()):
    conn = sqlite3.connect(DB)
    try:
        return conn.execute(sql, args).fetchall()
    finally:
        conn.close()


admin = login("admin@pcxx.local", "Admin@12345")
operator = login("operator@pcxx.local", "Ops@12345")
viewer = login("viewer@pcxx.local", "Viewer@12345")

print("\n=== 一、镜像仓库模块 ===")

status, _ = call("GET", "/api/registries")
check("未登录不能读取仓库列表（401）", status == 401, f"status={status}")

status, body = call("GET", "/api/registries", token=viewer)
items = (body or {}).get("items", [])
demo = next((x for x in items if x.get("demo")), None)
check("只读角色可查看仓库列表", status == 200 and len(items) >= 1, f"count={len(items)}")
check("平台自带仓库明确标注为演示", demo is not None and demo["name"].find("演示") >= 0,
      str(demo and demo["name"]))
check("演示仓库是初始默认来源", bool(demo and demo["isDefault"]), str(demo and demo["isDefault"]))
check("列表不回传密码字段", demo is not None and "password" not in demo,
      str(sorted(demo.keys())[:6] if demo else []))

status, opts = call("GET", "/api/registries/options", token=operator)
check("发布表单可读取镜像来源下拉", status == 200 and opts.get("defaultId") == demo["id"],
      f"status={status}, default={opts and opts.get('defaultId')}")
check("下拉项带 host 供前端拼地址", bool(opts and opts["items"][0].get("host")),
      str(opts and opts["items"][0].get("host")))

status, body = call("GET", f"/api/registries/{demo['id']}/images", token=viewer)
images = (body or {}).get("items", [])
check("演示仓库可浏览镜像", status == 200 and len(images) > 0, f"count={len(images)}")
check("演示镜像逐条标记 demo", all(x.get("demo") for x in images), str(len(images)))
check("镜像名与平台服务对应", any("order-api" in x["name"] for x in images),
      str([x["name"] for x in images[:3]]))

status, body = call(
    "GET", f"/api/registries/{demo['id']}/tags?repo=library/order-api", token=viewer)
tags = (body or {}).get("items", [])
check("演示仓库可浏览 tag", status == 200 and len(tags) > 0, f"count={len(tags)}")
check("tag 含可发布语义版本", any(t["name"] == "v1.4.2" for t in tags),
      str([t["name"] for t in tags[:4]]))
check("tag 逐条标记 demo", all(t.get("demo") for t in tags))

status, _ = call("GET", f"/api/registries/{demo['id']}/tags", token=viewer)
check("缺少 repo 参数被拒绝（422）", status == 422, f"status={status}")
status, _ = call("GET", f"/api/registries/{demo['id']}/tags?repo=../etc", token=viewer)
check("镜像名路径穿越被拒绝（422）", status == 422, f"status={status}")

status, body = call("POST", f"/api/registries/{demo['id']}/test", token=viewer)
result = (body or {}).get("result", {})
check("演示仓库测试连接成功但不连外网", status == 200 and result.get("ok") and "演示" in result.get("message", ""),
      str(result.get("message")))

status, body = call("GET", f"/api/registries/{demo['id']}/image-repo?service=order-api", token=operator)
check("按服务生成完整镜像地址", status == 200 and body.get("imageRepo") == "demo.registry.invalid/library/order-api",
      str(body))
status, _ = call("GET", f"/api/registries/{demo['id']}/image-repo", token=operator)
check("缺少 service 参数被拒绝（422）", status == 422, f"status={status}")

# ── 真实仓库：凭据加密 + 不可达错误路径 ──────────────────────
REG_NAME = "冒烟-不可达仓库"
for row in db_query("SELECT id FROM image_registries WHERE name = ?", (REG_NAME,)):
    call("DELETE", f"/api/registries/{row[0]}", token=admin)

status, body = call("POST", "/api/registries", {
    "name": REG_NAME, "kind": "docker", "url": "http://127.0.0.1:9",
    "username": "smoke", "password": "S3cret-Smoke", "project": "library",
    "insecureTls": False, "enabled": True,
}, token=admin)
created = (body or {}).get("registry", {})
reg_id = created.get("id", "")
check("管理员可添加镜像仓库（201）", status == 201 and bool(reg_id), f"status={status}")
check("列表只显示 hasCredential 不显示密码", created.get("hasCredential") is True and "password" not in created,
      str(sorted(created.keys())[:6]))

sealed = db_query("SELECT password FROM image_registries WHERE id = ?", (reg_id,))
check("密码以 AES-256-GCM 密文落库", bool(sealed) and sealed[0][0].startswith("enc:v1:")
      and "S3cret-Smoke" not in sealed[0][0], str(sealed and sealed[0][0][:20]))

status, body = call("GET", "/api/registries", token=operator)
items = (body or {}).get("items", [])
real = next((x for x in items if x["id"] == reg_id), None)
demo_now = next((x for x in items if x.get("demo")), None)
check("录入真实仓库后自动成为默认", bool(real and real["isDefault"]), str(real and real["isDefault"]))
check("演示仓库不再冒充默认来源", bool(demo_now and not demo_now["isDefault"]))

status, body = call("POST", f"/api/registries/{reg_id}/test", token=admin)
result = (body or {}).get("result", {})
check("不可达仓库测试返回 ok=false", status == 200 and result.get("ok") is False and bool(result.get("message")),
      str(result.get("message"))[:80])
status, body = call("GET", "/api/registries", token=admin)
check("探测失败写入 lastStatus", any(x["id"] == reg_id and x["lastStatus"] == "failed"
                                 for x in (body or {}).get("items", [])))

status, body = call("GET", f"/api/registries/{reg_id}/images", token=admin)
check("不可达仓库读镜像列表明确报错（502）", status == 502, f"status={status}")

old_sealed = sealed[0][0]
status, body = call("PATCH", f"/api/registries/{reg_id}", {
    "name": REG_NAME, "kind": "harbor", "url": "http://127.0.0.1:9",
    "username": "smoke", "password": "", "project": "team-a",
    "insecureTls": True, "enabled": True,
}, token=admin)
updated = (body or {}).get("registry", {})
new_sealed = db_query("SELECT password FROM image_registries WHERE id = ?", (reg_id,))
check("编辑仓库只改配置不丢凭据", status == 200 and updated.get("project") == "team-a"
      and updated.get("kind") == "harbor" and new_sealed[0][0] == old_sealed,
      f"status={status}, project={updated.get('project')}")

status, _ = call("POST", "/api/registries", {
    "name": REG_NAME, "kind": "docker", "url": "http://127.0.0.1:9",
}, token=admin)
check("同名仓库被拒绝（409）", status == 409, f"status={status}")
status, _ = call("POST", "/api/registries", {
    "name": "冒烟-非法类型", "kind": "quay", "url": "http://127.0.0.1:9",
}, token=admin)
check("未知仓库类型被拒绝（422）", status == 422, f"status={status}")
status, _ = call("POST", "/api/registries", {
    "name": "冒烟-非法地址", "kind": "docker", "url": "ftp://example.com",
}, token=admin)
check("非 http(s) 地址被拒绝（422）", status == 422, f"status={status}")

status, _ = call("POST", f"/api/registries/{demo['id']}/default", token=admin)
status, opts = call("GET", "/api/registries/options", token=operator)
check("可手动切回演示仓库为默认", status == 200 and opts.get("defaultId") == demo["id"],
      str(opts and opts.get("defaultId")))
status, _ = call("POST", f"/api/registries/{reg_id}/default", token=admin)
status, opts = call("GET", "/api/registries/options", token=operator)
check("可切回真实仓库为默认", status == 200 and opts.get("defaultId") == reg_id)

status, _ = call("POST", "/api/registries", {
    "name": "冒烟-越权", "kind": "docker", "url": "http://127.0.0.1:9",
}, token=viewer)
check("只读角色不能添加仓库（403）", status == 403, f"status={status}")
status, _ = call("DELETE", f"/api/registries/{reg_id}", token=viewer)
check("只读角色不能删除仓库（403）", status == 403, f"status={status}")
status, _ = call("GET", "/api/registries/not-exist/images", token=admin)
check("不存在的仓库返回 404", status == 404, f"status={status}")

print("\n=== 二、一键重新发布 ===")

status, body = call("GET", "/api/releases?limit=200", token=operator)
releases = (body or {}).get("items", [])
active = {(x["serviceId"], x["env"]) for x in releases
          if x["status"] in ("pending_approval", "approved", "deploying")}
terminal = [x for x in releases if x["status"] in ("success", "failed", "cancelled", "rejected")
            and (x["serviceId"], x["env"]) not in active]
check("存在可复用的终态发布单", len(terminal) > 0, f"terminal={len(terminal)}, active={len(active)}")
if not terminal:
    print("无可复用发布单，跳过发布链路")
else:
    template = terminal[0]
    sid, env = template["serviceId"], template["env"]
    print(f"  模板：{template['serviceKey']} {template['version']} / {env} / {template['status']}")

    status, body = call("GET", f"/api/releases/latest?serviceId={sid}&env={env}", token=operator)
    latest = (body or {}).get("release", {})
    check("可查询最近一次可复用配置", status == 200 and latest.get("serviceId") == sid
          and latest.get("env") == env and latest.get("status") in
          ("success", "failed", "cancelled", "rejected"), f"status={status}")
    # LatestTerminal 让成功单优先：可复用配置不该是一条失败的单。
    success_exists = any(x["serviceId"] == sid and x["env"] == env and x["status"] == "success"
                         for x in terminal)
    check("成功发布的配置优先被复用", (not success_exists) or latest.get("status") == "success",
          f"latest={latest.get('status')}")
    check("确认信息含目标与镜像", bool(latest.get("target")) and bool(latest.get("image")),
          str(latest.get("image")))
    status, _ = call("GET", "/api/releases/latest?serviceId=x", token=operator)
    check("latest 缺少 env 被拒绝（422）", status == 422, f"status={status}")

    status, body = call("POST", f"/api/releases/{template['id']}/redeploy",
                        {"skipBuild": True, "dryRun": True}, token=operator)
    rel = (body or {}).get("release", {})
    rid = rel.get("id", "")
    check("一键发布返回 201 且立即进入执行态", status == 201 and rel.get("status") == "approved",
          f"status={status}, state={rel.get('status')}")
    check("新发布单标记 skipBuild", rel.get("skipBuild") is True)
    check("新发布单记录来源发布单", rel.get("redeployFrom") == template["id"],
          str(rel.get("redeployFrom")))
    check("目标与版本完整沿用模板", rel.get("targetType") == template["targetType"]
          and rel.get("version") == template["version"] and rel.get("image") == template["image"],
          f"{rel.get('version')} vs {template['version']}")

    approvals = db_query("SELECT status, decided_by_name, comment FROM approvals WHERE release_id = ?", (rid,))
    check("审批单自动放行并留痕", bool(approvals) and approvals[0][0] == "approved"
          and "一键重新发布" in (approvals[0][2] or ""), str(approvals[:1]))
    check("数据库写入 skip_build / redeploy_from",
          db_query("SELECT skip_build, redeploy_from FROM releases WHERE id = ?", (rid,)) == [(1, template["id"])])

    finished = wait_terminal(rid, operator)
    check("跳过构建的流水线执行成功", finished.get("status") == "success",
          f"status={finished.get('status')}, reason={finished.get('failureReason')}")
    steps = finished.get("steps", [])
    check("第 2 步换成「复用已有镜像」", len(steps) >= 2 and steps[1]["name"] == "复用已有镜像",
          str(steps[1]["name"] if len(steps) >= 2 else steps))
    check("日志明确说明跳过 Jenkins", len(steps) >= 2 and "跳过 Jenkins 构建" in steps[1]["detail"],
          str(steps[1]["detail"][:80] if len(steps) >= 2 else ""))
    check("未绑定仓库时提示不做强校验", len(steps) >= 2 and "未绑定镜像仓库" in steps[1]["detail"] or
          (len(steps) >= 2 and "演示仓库" in steps[1]["detail"]), "")
    check("五阶段流水线数量不变", len(steps) == 5, f"steps={len(steps)}")

    status, body = call("GET", "/api/audit?limit=100", token=admin)
    audit_text = json.dumps(body, ensure_ascii=False)
    check("一键发布写入审计", "release.redeploy" in audit_text and rid in audit_text)

    # 立即发布时换镜像：镜像 tag 未必是语义化版本，版本号与 tag 要能各管各的。
    custom_image = "registry.example.com/team/order-api:20261107-abc1234"
    status, body = call("POST", f"/api/releases/{template['id']}/redeploy", {
        "skipBuild": True, "dryRun": True, "version": "v9.9.7", "image": custom_image,
    }, token=operator)
    rel3 = (body or {}).get("release", {})
    check("可携带自选镜像一键发布（201）", status == 201 and rel3.get("image") == custom_image,
          f"status={status}, image={rel3.get('image')}")
    check("镜像 tag 与发布版本号解耦", rel3.get("version") == "v9.9.7"
          and (rel3.get("target") or {}).get("imageRepo") == "registry.example.com/team/order-api",
          f"{rel3.get('version')} / {(rel3.get('target') or {}).get('imageRepo')}")
    check("数据库记录本次发布镜像", bool(rel3.get("id")) and
          db_query("SELECT image FROM releases WHERE id = ?", (rel3["id"],)) == [(custom_image,)])
    if rel3.get("id"):
        finished3 = wait_terminal(rel3["id"], operator)
        check("自选镜像的发布可正常跑完", finished3.get("status") == "success",
              f"status={finished3.get('status')}, reason={finished3.get('failureReason')}")

    status, _ = call("POST", f"/api/releases/{template['id']}/redeploy",
                     {"skipBuild": True, "dryRun": True, "image": "http://bad image"}, token=operator)
    check("非法镜像地址被拒绝（422）", status == 422, f"status={status}")

    status, _ = call("POST", f"/api/releases/{template['id']}/redeploy",
                     {"skipBuild": True, "dryRun": True, "version": "bad-version"}, token=operator)
    check("非法版本号覆盖被拒绝（422）", status == 422, f"status={status}")
    status, _ = call("POST", f"/api/releases/{template['id']}/redeploy",
                     {"skipBuild": True, "dryRun": True}, token=viewer)
    check("只读角色不能一键发布（403）", status == 403, f"status={status}")
    status, _ = call("POST", "/api/releases/redeploy",
                     {"serviceId": "no-such-service", "env": "prod"}, token=operator)
    check("不存在服务/环境返回 404", status == 404, f"status={status}")

    # 进行中的单不能当模板，也不能与同组合活跃单并行。
    status, body = call("POST", "/api/releases", {
        "serviceId": sid, "env": env, "version": "v9.9.8", "branch": "master",
        "dryRun": True, "target": {"type": "vm"},
    }, token=operator)
    pending = (body or {}).get("release", {})
    pending_id = pending.get("id", "")
    check("构造待审批发布单成功", status == 201 and bool(pending_id), f"status={status}")
    if pending_id:
        status, _ = call("POST", f"/api/releases/{pending_id}/redeploy",
                         {"skipBuild": True}, token=operator)
        check("进行中的发布单不能当模板（409）", status == 409, f"status={status}")
        status, _ = call("POST", f"/api/releases/{template['id']}/redeploy",
                         {"skipBuild": True, "dryRun": True}, token=operator)
        check("同服务同环境有进行中单时拒绝（409）", status == 409, f"status={status}")
        status, _ = call("POST", f"/api/releases/{pending_id}/cancel", token=operator)
        check("撤回测试发布单", status == 200, f"status={status}")

    status, body = call("POST", "/api/releases/redeploy", {
        "serviceId": sid, "env": env, "skipBuild": True, "dryRun": True, "version": "v9.9.9",
    }, token=operator)
    rel2 = (body or {}).get("release", {})
    check("按服务+环境一键发布（201）", status == 201 and bool(rel2.get("id")), f"status={status}")
    check("可覆盖版本号但保留目标", rel2.get("version") == "v9.9.9"
          and rel2.get("targetType") == template["targetType"], str(rel2.get("version")))
    check("新单仍记录复用来源", bool(rel2.get("redeployFrom")), str(rel2.get("redeployFrom")))
    if rel2.get("id"):
        finished2 = wait_terminal(rel2["id"], operator)
        check("按服务发起的一键发布执行成功", finished2.get("status") == "success",
              f"status={finished2.get('status')}")

print("\n=== 三、新建发布绑定镜像仓库 ===")

status, body = call("GET", "/api/releases?limit=200", token=operator)
releases = (body or {}).get("items", [])
active = {(x["serviceId"], x["env"]) for x in releases
          if x["status"] in ("pending_approval", "approved", "deploying")}
status, services_body = call("GET", "/api/services", token=operator)
free = None
for svc in (services_body or {}).get("items", []):
    for t in svc.get("targets", []):
        if (svc["id"], t["env"]) not in active:
            free = (svc, t["env"])
            break
    if free:
        break
check("存在空闲服务/环境组合", free is not None)
if free:
    svc, env = free
    image_repo = f"demo.registry.invalid/library/{svc['key']}"
    status, body = call("POST", "/api/releases", {
        "serviceId": svc["id"], "env": env, "version": "v8.8.8", "branch": "master",
        "dryRun": True, "skipBuild": True,
        "target": {"type": "vm", "imageRepo": image_repo, "registryId": demo["id"]},
    }, token=admin)
    rel3 = (body or {}).get("release", {})
    rid3 = rel3.get("id", "")
    check("新建发布可绑定镜像来源并跳过构建", status == 201 and rel3.get("skipBuild") is True
          and rel3.get("registryId") == demo["id"], f"status={status}")
    check("镜像地址使用所选仓库前缀", rel3.get("image") == f"{image_repo}:v8.8.8",
          str(rel3.get("image")))
    if rid3:
        status, aps = call("GET", "/api/approvals?status=pending", token=admin)
        entry = next((x for x in (aps or {}).get("items", []) if x["releaseId"] == rid3), None)
        if entry:
            status, _ = call("POST", f"/api/approvals/{entry['id']}/approve",
                             {"comment": "镜像仓库联动冒烟"}, token=admin)
            check("管理员可审批该发布单", status == 200, f"status={status}")
        done = wait_terminal(rid3, admin)
        check("绑定演示仓库的发布执行成功（不阻断）", done.get("status") == "success",
              f"status={done.get('status')}, reason={done.get('failureReason')}")
        step2 = done.get("steps", [{}])[1]
        check("日志说明演示仓库未做强校验", "演示仓库" in step2.get("detail", ""),
              step2.get("detail", "")[:90])

# 清理测试仓库；演示仓库保留，删除后默认会自动回落到它。
status, _ = call("DELETE", f"/api/registries/{reg_id}", token=admin)
check("删除测试仓库（204）", status == 204, f"status={status}")
status, opts = call("GET", "/api/registries/options", token=operator)
check("删除默认仓库后自动回落", opts.get("defaultId") == demo["id"], str(opts and opts.get("defaultId")))

passed = sum(1 for r in results if r)
print(f"\n{passed}/{len(results)} 通过")
sys.exit(0 if passed == len(results) else 1)

#!/usr/bin/env python3
"""把本地 maven 本地仓库目录批量上传到 Nexus 的 maven2 hosted 仓库。

目录结构就是 maven 布局（group/artifact/version/file），拆出
groupId/artifactId/version 后走 Nexus 的 components REST API 上传。
端点与凭据全部由环境变量传入，文件内不含任何地址或账号信息。
"""
import os
import subprocess
import sys

ROOT = sys.argv[1]
REPO = sys.argv[2] if len(sys.argv) > 2 else 'maven-releases'
BASE = os.environ.get('NEXUS_BASE', '')
USER = os.environ.get('NEXUS_USER', '')
PASS = os.environ.get('NEXUS_PASS', '')
if not (BASE and USER and PASS):
    sys.exit('缺少 NEXUS_BASE / NEXUS_USER / NEXUS_PASS')
NEXUS = f'{BASE}/service/rest/v1/components?repository={REPO}'

items = {}
for dirpath, _dirnames, filenames in os.walk(ROOT):
    for f in filenames:
        if not f.endswith(('.jar', '.pom')):
            continue
        path = os.path.join(dirpath, f)
        parts = os.path.relpath(path, ROOT).split(os.sep)
        if len(parts) < 4:
            continue
        version, artifact = parts[-2], parts[-3]
        group = '.'.join(parts[:-3])
        ext = 'jar' if f.endswith('.jar') else 'pom'
        items.setdefault((group, artifact, version), {})[ext] = path

repo_url = f'{BASE}/repository/{REPO}'


def already_there(group, artifact, version, ext):
    """仓库是 ALLOW_ONCE，已存在的版本重复部署会 400，先用 HEAD 跳过。"""
    rel = '/'.join(group.split('.')) + f'/{artifact}/{version}/{artifact}-{version}.{ext}'
    res = subprocess.run(
        ['curl', '-s', '-o', '/dev/null', '-w', '%{http_code}',
         '-u', f'{USER}:{PASS}', f'{repo_url}/{rel}'],
        capture_output=True, text=True,
    )
    return res.stdout.strip() == '200'


ok = fail = skip = 0
for (group, artifact, version), files in sorted(items.items()):
    first_ext = 'pom' if 'pom' in files else 'jar'
    if already_there(group, artifact, version, first_ext):
        skip += 1
        continue
    cmd = ['curl', '-s', '-o', '/dev/null', '-w', '%{http_code}',
           '-u', f'{USER}:{PASS}', NEXUS,
           '-F', f'maven2.groupId={group}',
           '-F', f'maven2.artifactId={artifact}',
           '-F', f'maven2.version={version}']
    idx = 1
    for ext in ('pom', 'jar'):
        path = files.get(ext)
        if not path:
            continue
        cmd += ['-F', f'maven2.asset{idx}=@{path}', '-F', f'maven2.asset{idx}.extension={ext}']
        idx += 1
    if idx == 1:
        skip += 1
        continue
    res = subprocess.run(cmd, capture_output=True, text=True)
    code = res.stdout.strip()
    if code in ('200', '204'):
        ok += 1
    else:
        fail += 1
        sys.stderr.write(f'FAIL {code} {group}:{artifact}:{version} {res.stderr.strip()[:120]}\n')

print(f'components={len(items)} uploaded={ok} failed={fail} skipped={skip}')

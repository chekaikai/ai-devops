#!/usr/bin/env bash
# 在 41 上验证：maven 3.9 + settings.xml <proxies>（http/https 双协议）经 squid 拉依赖。
# 目的：确认 compile 容器里应该生成什么 settings.xml，以及代理是否真的被 maven 使用。
set -uo pipefail

IMG=ctmc-nexus-01:5000/ops-platform/maven:3.9-temurin-17-alpine
WORK=/tmp/m2probe
PROXY_HOST=172.16.111.41
PROXY_PORT=3128

rm -rf "$WORK"
mkdir -p "$WORK/repo"
chmod -R 777 "$WORK"

cat > "$WORK/settings.xml" <<'EOF'
<?xml version="1.0" encoding="UTF-8"?>
<settings xmlns="http://maven.apache.org/SETTINGS/1.0.0">
  <localRepository>/m2/repo</localRepository>
  <proxies>
    <proxy>
      <id>squid-http</id>
      <active>true</active>
      <protocol>http</protocol>
      <host>172.16.111.41</host>
      <port>3128</port>
      <nonProxyHosts>localhost|127.0.0.1</nonProxyHosts>
    </proxy>
    <proxy>
      <id>squid-https</id>
      <active>true</active>
      <protocol>https</protocol>
      <host>172.16.111.41</host>
      <port>3128</port>
      <nonProxyHosts>localhost|127.0.0.1</nonProxyHosts>
    </proxy>
  </proxies>
</settings>
EOF

echo "===== squid access log before ====="
sudo tail -n 3 /var/log/squid/access.log 2>/dev/null || echo "(no access log)"

echo "===== mvn dependency:get via proxy ====="
sudo docker run --rm --network host -v "$WORK":/m2 -w /tmp "$IMG" \
  sh -c 'mvn -B -ntp -s /m2/settings.xml org.apache.maven.plugins:maven-dependency-plugin:3.6.1:get -Dartifact=org.apache.maven.plugins:maven-clean-plugin:3.2.0' 2>&1 | tail -25

echo "===== squid access log after ====="
sudo tail -n 8 /var/log/squid/access.log 2>/dev/null || echo "(no access log)"

echo "===== repo content ====="
find "$WORK/repo" -name "*.pom" | head -5
du -sh "$WORK/repo"

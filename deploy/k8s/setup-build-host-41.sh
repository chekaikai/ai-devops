set -e
# 41 构建机 docker 配置：Docker Hub 不可直连，走 daocloud 加速；nexus 为 HTTP 仓库，加入免 TLS 名单。
mkdir -p /etc/docker
[ -f /etc/docker/daemon.json ] && cp /etc/docker/daemon.json /etc/docker/daemon.json.bak.$(date +%Y%m%d%H%M%S)
cat > /etc/docker/daemon.json <<'EOF'
{
  "registry-mirrors": ["https://docker.m.daocloud.io"],
  "insecure-registries": ["172.16.111.45:5000", "ctmc-nexus-01:5000"],
  "log-driver": "json-file",
  "log-opts": { "max-size": "100m", "max-file": "3" },
  "max-concurrent-downloads": 10
}
EOF

# 41 上没有 ctmc-nexus-01 的解析，镜像仓库用域名引用，补一条 hosts
if ! grep -q "ctmc-nexus-01" /etc/hosts; then
  echo "172.16.111.45 ctmc-nexus-01 ctmc-nexus.qjjyc.com" >> /etc/hosts
fi

systemctl enable --now docker
sleep 3
docker version --format 'client={{.Client.Version}} server={{.Server.Version}}'
echo "--- info ---"
docker info 2>/dev/null | grep -A2 -E "Registry Mirrors|Insecure Registries"

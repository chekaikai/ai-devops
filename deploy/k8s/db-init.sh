#!/usr/bin/env bash
# 在 172.16.111.49:3306 的 test 库里初始化 ai-devops schema（init.sql）。
# 已存在表时不再重复执行（init.sql 不可重复跑）。
set -uo pipefail

IMG="docker.m.daocloud.io/library/mysql:8.0"
SQL_DIR="/home/test/ai-devops/backend/sql"
DBHOST="172.16.111.49"
DBUSER="test"
DBPASS='test-1234!'
DBNAME="test"

run_sql() {  # $1 = SQL 语句
  docker run --rm "$IMG" mysql --ssl-mode=DISABLED -h "$DBHOST" -u "$DBUSER" -p"$DBPASS" \
    -N -B -e "$1" 2>/dev/null
}

echo "=== 当前表数量 ==="
CNT=$(run_sql "SELECT COUNT(*) FROM information_schema.tables WHERE table_schema='$DBNAME';")
echo "tables=$CNT"

if [ "${CNT:-0}" -gt 0 ]; then
  echo "=== 库中已有表，跳过 init.sql ==="
  run_sql "SHOW TABLES;" | head -40
  exit 0
fi

echo "=== 执行 init.sql ==="
docker run --rm -v "$SQL_DIR:/sql:ro" "$IMG" \
  sh -c "mysql --ssl-mode=DISABLED -h $DBHOST -u $DBUSER -p'$DBPASS' $DBNAME < /sql/init.sql" 2>&1 | grep -v "Using a password" || true

echo "=== 结果 ==="
CNT2=$(run_sql "SELECT COUNT(*) FROM information_schema.tables WHERE table_schema='$DBNAME';")
echo "tables_after=$CNT2"
run_sql "SELECT version, name FROM schema_migrations ORDER BY version;" | tail -5

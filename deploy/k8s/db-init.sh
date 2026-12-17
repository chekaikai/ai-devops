#!/usr/bin/env bash
set -euo pipefail
: "${DBHOST:?}" "${DBUSER:?}" "${DBPASS:?}" "${DBNAME:?}"
export MYSQL_PWD="$DBPASS"
sql_dir="$(cd "$(dirname "$0")/../../backend/sql" && pwd)"
mysql=(docker run --rm -i -e MYSQL_PWD "${MYSQL_IMAGE:-docker.m.daocloud.io/library/mysql:8.0}" mysql -h "$DBHOST" -P "${DBPORT:-3306}" -u "$DBUSER" --database="$DBNAME" -N -B)
count=$("${mysql[@]}" -e 'SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE()')
if [[ "$count" == 0 ]]; then
  "${mysql[@]}" < "$sql_dir/init.sql"
fi
version=$("${mysql[@]}" -e 'SELECT COALESCE(MAX(version),0) FROM schema_migrations')
if (( version < 19 )); then
  echo "数据库版本为 $version，需升级到 v19：结构不一致时先执行 backend/sql/repair_schema.sql，再执行增量迁移（upgrade-18-to-19.sql）" >&2
  exit 1
fi
echo "数据库已就绪，schema 版本 $version"

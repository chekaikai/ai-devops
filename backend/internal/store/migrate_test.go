package store

import (
	"strings"
	"testing"
)

func TestSplitStatements(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want []string
	}{
		{
			name: "simple",
			in:   "CREATE TABLE a (id INT);\nINSERT INTO a VALUES (1);",
			want: []string{"CREATE TABLE a (id INT)", "INSERT INTO a VALUES (1)"},
		},
		{
			name: "semicolon inside string",
			in:   "INSERT INTO a VALUES ('x;y'); UPDATE a SET v = 'z';",
			want: []string{"INSERT INTO a VALUES ('x;y')", "UPDATE a SET v = 'z'"},
		},
		{
			name: "line comment",
			in:   "-- 注释里有分号 ; 不应切分\nSELECT 1; # 井号注释 ;\nSELECT 2",
			want: []string{"SELECT 1", "SELECT 2"},
		},
		{
			name: "block comment",
			in:   "SELECT 1 /* 注释 ; */;\nSELECT 2;",
			want: []string{"SELECT 1", "SELECT 2"},
		},
		{
			name: "backtick identifier",
			in:   "SELECT `key;col` FROM settings;",
			want: []string{"SELECT `key;col` FROM settings"},
		},
		{
			name: "escaped quote",
			in:   "INSERT INTO a VALUES ('it''s;ok');",
			want: []string{"INSERT INTO a VALUES ('it''s;ok')"},
		},
		{
			name: "trailing statement",
			in:   "SELECT 1; SELECT 2",
			want: []string{"SELECT 1", "SELECT 2"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := splitStatements(tt.in)
			if err != nil {
				t.Fatalf("splitStatements() error = %v", err)
			}
			if len(got) != len(tt.want) {
				t.Fatalf("got %d statements %q, want %d %q", len(got), got, len(tt.want), tt.want)
			}
			for i := range got {
				if got[i] != tt.want[i] {
					t.Errorf("statement %d = %q, want %q", i, got[i], tt.want[i])
				}
			}
		})
	}
}

func TestSplitStatementsUnclosedQuote(t *testing.T) {
	if _, err := splitStatements("SELECT 'unterminated"); err == nil {
		t.Fatal("expected error for unclosed quote")
	}
}

func TestBaselineMigrationLoads(t *testing.T) {
	list, err := loadMigrations()
	if err != nil {
		t.Fatalf("loadMigrations() error = %v", err)
	}
	if len(list) == 0 {
		t.Fatal("no migrations embedded")
	}
	if list[0].version != 1 {
		t.Fatalf("first migration version = %d, want 1", list[0].version)
	}

	statements, err := splitStatements(list[0].sql)
	if err != nil {
		t.Fatalf("splitStatements(baseline) error = %v", err)
	}

	var creates int
	for _, stmt := range statements {
		if strings.HasPrefix(strings.ToUpper(stmt), "CREATE TABLE") {
			creates++
		}
	}
	// 22 张业务表 + 示例仓库 INSERT。数量变化时同步更新这里，
	// 防止「新增表忘了写进基线」或「迁移文件被误删」。
	if creates != 22 {
		t.Errorf("baseline contains %d CREATE TABLE statements, want 22", creates)
	}
}

package hosts

import (
	"context"
	"log/slog"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/pcxx/ops-platform/internal/config"
	"github.com/pcxx/ops-platform/internal/cryptox"
	"github.com/pcxx/ops-platform/internal/store"
)

func TestIsolatedHostRotation(t *testing.T) {
	dsn := os.Getenv("PHASE2_TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("requires isolated MySQL")
	}
	ctx := context.Background()
	db, err := store.Open(ctx, dsn, "/nonexistent-migrations")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	repo := NewRepository(db)
	old, _ := cryptox.New([]byte("0123456789abcdef0123456789abcdef"))
	current, _ := cryptox.New([]byte("0123456789abcdef0123456789abcde0"))
	encrypted, _ := old.Encrypt("fixture-password")
	row := Row{ID: uuid.NewString(), Name: uuid.NewString(), SSHPassword: encrypted, IP: "192.0.2.1", Env: "fixture", GroupName: "fixture"}
	if err = repo.Insert(ctx, row); err != nil {
		t.Fatal(err)
	}
	defer repo.Delete(ctx, row.ID)
	svc := NewService(repo, nil, nil, current, config.SSHCredential{}, slog.Default())
	if !svc.toView(row, nil).SSH.CredentialInvalid {
		t.Fatal("undetected key mismatch")
	}
	if _, err = svc.EncryptLegacyCredentials(ctx, old); err != nil {
		t.Fatal(err)
	}
	got, err := repo.FindByID(ctx, row.ID)
	if err != nil || got == nil {
		t.Fatal(err)
	}
	if plain, e := current.Decrypt(got.SSHPassword); e != nil || plain != "fixture-password" || !cryptox.IsEncrypted(got.SSHPassword) {
		t.Fatal("migration failed")
	}
	if e := repo.UpdateEncryptedPassword(ctx, row.ID, encrypted, "stale"); e != nil {
		t.Fatal(e)
	}
	check, e := repo.FindByID(ctx, row.ID)
	if e != nil || check.SSHPassword != got.SSHPassword {
		t.Fatal("stale update overwrote new credentials")
	}
}

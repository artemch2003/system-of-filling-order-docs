package postgres_test

import (
	"context"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"order-fill/backend/services/inbound-service/internal/domain"
	"order-fill/backend/services/inbound-service/internal/migrate"
	"order-fill/backend/services/inbound-service/internal/service/inbound"
	"order-fill/backend/services/inbound-service/internal/storage/postgres"
)

// Each replica has a separate connection pool, limited to one connection.
// This catches nested pool acquisitions while an ingest transaction is open.
func checklistPool(t *testing.T, dsn, schema string) *pgxpool.Pool {
	t.Helper()
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.MaxConns = 1
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func TestInboundDatabaseChecklist(t *testing.T) {
	dsn := os.Getenv("INBOUND_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set INBOUND_TEST_DATABASE_URL to run with a dedicated PostgreSQL database")
	}
	admin, err := pgxpool.New(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(admin.Close)
	schema := "orderfill_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	// The identifier consists exclusively of our fixed prefix and random hex.
	if _, err := admin.Exec(t.Context(), "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := admin.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE"); err != nil {
			t.Errorf("drop test schema: %v", err)
		}
	})
	pool := checklistPool(t, dsn, schema)
	store := postgres.New(pool)
	old, err := os.ReadFile("../../migrate/migrations/00001_init.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), string(old)); err != nil {
		t.Fatal(err)
	}
	_, err = pool.Exec(t.Context(), `
		INSERT INTO company_inbound(company_id,receive_address,allowed_from)
		VALUES ('demo','school@example.test',ARRAY['demo@example.test']);
		INSERT INTO inbound_message(id,provider_message_id,company_id,status)
		VALUES ('legacy','legacy','demo','received');
		INSERT INTO inbound_attachment(id,message_id,name,object_key)
		VALUES ('old-file','legacy','old.xlsx','old-key');`)
	if err != nil {
		t.Fatal(err)
	}
	// The legacy schema accepted two companies sharing the same sender.
	// Keep both until an operator assigns the correct second address.
	_, err = pool.Exec(t.Context(), `
		INSERT INTO company_inbound(company_id,receive_address,allowed_from)
		VALUES ('other','other@example.test',ARRAY['DEMO@example.test']);
		INSERT INTO inbound_attachment(id,message_id,name,object_key,size)
		VALUES ('legacy-invalid','legacy','old.xlsx','legacy-key',-1);`)
	if err != nil {
		t.Fatal(err)
	}
	err = migrate.Up(t.Context(), pool)
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	if !ok || pgErr.Code != "23505" {
		t.Fatalf("want ambiguous-sender migration conflict, got %v", err)
	}
	var surviving int
	if err := pool.QueryRow(t.Context(), "SELECT count(*) FROM company_inbound").Scan(&surviving); err != nil || surviving != 2 {
		t.Fatalf("companies after rejected upgrade: %d, err=%v", surviving, err)
	}
	if _, err := pool.Exec(t.Context(), `UPDATE company_inbound SET allowed_from=ARRAY['other@example.test'] WHERE company_id='other'`); err != nil {
		t.Fatal(err)
	}
	if err := migrate.Up(t.Context(), pool); err != nil {
		t.Fatal(err)
	}

	t.Run("case7_migrate_existing_data", func(t *testing.T) {
		if err := migrate.Up(t.Context(), pool); err != nil {
			t.Fatal(err)
		}
		var validated bool
		if err := pool.QueryRow(t.Context(), `SELECT convalidated FROM pg_constraint WHERE conrelid='inbound_attachment'::regclass AND conname='inbound_attachment_nonnegative_size'`).Scan(&validated); err != nil || validated {
			t.Fatalf("expected a pending validation of legacy data, got %t, %v", validated, err)
		}
		var oldSize int64
		if err := pool.QueryRow(t.Context(), `SELECT size FROM inbound_attachment WHERE id='legacy-invalid'`).Scan(&oldSize); err != nil || oldSize != -1 {
			t.Fatalf("legacy size changed: %d, err=%v", oldSize, err)
		}
		if _, err := pool.Exec(t.Context(), `UPDATE inbound_attachment SET size=1 WHERE id='legacy-invalid'; ALTER TABLE inbound_attachment VALIDATE CONSTRAINT inbound_attachment_nonnegative_size`); err != nil {
			t.Fatal(err)
		}
		company, err := store.GetCompanyInbound(t.Context(), "demo")
		if err != nil || company.SenderEmail != "demo@example.test" {
			t.Fatalf("migrated company: %+v, %v", company, err)
		}
		mail, err := store.GetMessage(t.Context(), "legacy")
		if err != nil || mail.CompanyID != "demo" || mail.Status != domain.StatusReceived {
			t.Fatalf("migrated message: %+v, %v", mail, err)
		}
		files, err := store.GetMessageAttachments(t.Context(), "legacy")
		if err != nil || len(files) != 2 || !slices.ContainsFunc(files, func(f domain.Attachment) bool { return f.ID == "old-file" && f.ObjectKey == "old-key" }) {
			t.Fatalf("migrated attachments: %+v, %v", files, err)
		}
		assertCounts(t, pool, "legacy", 1, 2)
		t.Log("old sender, mail ID, company and attachment key preserved after upgrade and restart of migrations")
	})

	t.Run("case2_direct_database_constraints", func(t *testing.T) {
		for _, c := range []struct{ name, query, code string }{
			{"required_name", `INSERT INTO inbound_attachment(id,message_id,name,object_key) VALUES('bad','legacy',NULL,'k')`, "23502"},
			{"missing_mail", `INSERT INTO inbound_attachment(id,message_id,name,object_key) VALUES('bad','missing','n','k')`, "23503"},
			{"unknown_status", `UPDATE inbound_message SET status='impossible' WHERE id='legacy'`, "23514"},
			{"negative_bytes", `UPDATE inbound_message SET total_bytes=-1 WHERE id='legacy'`, "23514"},
			{"negative_count", `UPDATE inbound_message SET attachment_count=-1 WHERE id='legacy'`, "23514"},
			{"negative_size", `UPDATE inbound_attachment SET size=-1 WHERE id='old-file'`, "23514"},
			{"duplicate_provider", `INSERT INTO inbound_message(id,provider_message_id,company_id) VALUES('bad','legacy','demo')`, "23505"},
			{"negative_settings", `INSERT INTO inbound_settings(webhook_count) VALUES(-1)`, "23514"},
		} {
			t.Run(c.name, func(t *testing.T) {
				_, err := pool.Exec(t.Context(), c.query)
				pgErr, ok := errors.AsType[*pgconn.PgError](err)
				if !ok || pgErr.Code != c.code {
					t.Fatalf("want SQLSTATE %s, got %v", c.code, err)
				}
			})
		}
		for _, status := range []domain.InboundStatus{domain.StatusReceived, domain.StatusProcessed, domain.StatusErrorUnknownAddress, domain.StatusErrorMismatchFrom, domain.StatusErrorNoAttachments, domain.StatusErrorTooLarge} {
			if _, err := pool.Exec(t.Context(), `UPDATE inbound_message SET status=$1,attachment_count=0,total_bytes=0 WHERE id='legacy'`, status); err != nil {
				t.Fatalf("valid boundary %s: %v", status, err)
			}
		}
	})

	t.Run("case4_transaction_rollback", func(t *testing.T) {
		msg := domain.MessageSummary{ID: "rollback", ProviderMessageID: "rollback", CompanyID: "demo", Status: domain.StatusReceived, AttachmentCount: 2}
		first := domain.Attachment{ID: "new-attachment", MessageID: msg.ID, Name: "test.xlsx", ObjectKey: "k"}
		second := first
		// The duplicate primary key fails after the mail and first attachment INSERTs.
		err := store.SaveMessage(t.Context(), msg, []domain.Attachment{first, second}, nil)
		pgErr, ok := errors.AsType[*pgconn.PgError](err)
		if !ok || pgErr.Code != "23505" {
			t.Fatalf("expected second INSERT to fail, got %v", err)
		}
		assertCounts(t, pool, msg.ProviderMessageID, 0, 0)
		second.ID = "second-attachment"
		if err = store.SaveMessage(t.Context(), msg, []domain.Attachment{first, second}, nil); err != nil {
			t.Fatal(err)
		}
		assertCounts(t, pool, msg.ProviderMessageID, 1, 2)
	})

	t.Run("case4_object_write_failure_and_retry", func(t *testing.T) {
		blobs := &countObjects{failAt: 2}
		svc := inbound.New(store, blobs)
		payload := []byte(`{"message_id":"retry-upload","envelope":{"from":"demo@example.test"},"attachments":[{"file_name":"a.xlsx","content":"YQ=="},{"file_name":"b.xlsx","content":"Yg=="}]}`)
		if _, err := svc.IngestWebhook(t.Context(), payload); err == nil {
			t.Fatal("expected second object write to fail")
		}
		assertCounts(t, pool, "retry-upload", 0, 0)
		if _, err := svc.IngestWebhook(t.Context(), payload); err != nil {
			t.Fatal(err)
		}
		assertCounts(t, pool, "retry-upload", 1, 2)
		if len(blobs.keys) != 4 || blobs.keys[0] != blobs.keys[2] || blobs.keys[1] != blobs.keys[3] || blobs.keys[0] == blobs.keys[1] {
			t.Fatalf("retry must reuse the two distinct object keys, got %v", blobs.keys)
		}
	})
	t.Run("case5_concurrent_delivery", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
		defer cancel()
		var barrier sync.WaitGroup
		barrier.Add(2)
		ready := make(chan struct{})
		go func() { barrier.Wait(); close(ready) }()
		blobs := new(countObjects)
		replicas := []*inbound.Service{
			inbound.New(overlapStore{Store: store, arrived: &barrier, ready: ready}, blobs),
			inbound.New(overlapStore{Store: postgres.New(checklistPool(t, dsn, schema)), arrived: &barrier, ready: ready}, blobs),
		}
		payload := []byte(`{"message_id":"repeat","envelope":{"from":"demo@example.test"},"attachments":[{"file_name":"sample.xlsx","content":"ZGVtbw=="}]}`)
		results := make(chan error, len(replicas))
		for _, replica := range replicas {
			go func() { _, err := replica.IngestWebhook(ctx, payload); results <- err }()
		}
		for range replicas {
			select {
			case err := <-results:
				if err != nil {
					t.Fatal(err)
				}
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
		}
		if _, err := inbound.New(store, blobs).IngestWebhook(ctx, payload); err != nil {
			t.Fatal(err)
		}
		assertCounts(t, pool, "repeat", 1, 1)
		if len(blobs.keys) != 1 {
			t.Fatalf("got %d object writes, want 1", len(blobs.keys))
		}
		t.Log("2 overlapping calls and 1 later retry succeeded; 1 mail, 1 attachment, 1 object write")
	})
}

func assertCounts(t *testing.T, pool *pgxpool.Pool, id string, wantMail, wantAttachments int) {
	t.Helper()
	var mails, files int
	err := pool.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM inbound_message WHERE provider_message_id=$1),
		(SELECT count(*) FROM inbound_attachment a JOIN inbound_message m ON m.id=a.message_id WHERE m.provider_message_id=$1)`, id).Scan(&mails, &files)
	if err != nil || mails != wantMail || files != wantAttachments {
		t.Fatalf("%s: mail/attachment rows = %d/%d, want %d/%d, err=%v", id, mails, files, wantMail, wantAttachments, err)
	}
	t.Logf("%s: mail/attachment rows = %d/%d", id, mails, files)
}

// Make both callers observe the absent message before either of them can write.
type overlapStore struct {
	*postgres.Store
	arrived *sync.WaitGroup
	ready   <-chan struct{}
}

func (s overlapStore) MessageExists(ctx context.Context, id string) (bool, error) {
	exists, err := s.Store.MessageExists(ctx, id)
	s.arrived.Done()
	select {
	case <-s.ready:
		return exists, err
	case <-ctx.Done():
		return false, ctx.Err()
	}
}

type countObjects struct {
	sync.Mutex
	keys   []string
	failAt int
}

func (c *countObjects) Put(_ context.Context, key string, _ io.Reader, _ int64, _ string) error {
	c.Lock()
	defer c.Unlock()
	c.keys = append(c.keys, key)
	if len(c.keys) == c.failAt {
		return errors.New("scripted object store error")
	}
	return nil
}
func (c *countObjects) Get(context.Context, string) ([]byte, string, error) {
	return nil, "", errors.New("unused")
}

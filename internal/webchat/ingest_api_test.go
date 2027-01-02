package webchat

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestIngestMigrationSQLGuard(t *testing.T) {
	raw, err := migrationFiles.ReadFile("migrations/024_ingest_items.sql")
	if err != nil {
		t.Fatal(err)
	}
	sql := string(raw)
	if migrationTransactionControl.MatchString(sql) {
		t.Fatal("024_ingest_items.sql contains forbidden explicit transaction control")
	}
	for _, needle := range []string{
		"pa_webchat",
		"CREATE TABLE IF NOT EXISTS webchat.ingest_items",
		"ENABLE ROW LEVEL SECURITY",
		"FORCE ROW LEVEL SECURITY",
		"CREATE POLICY tenant ON webchat.ingest_items",
		"sha256_hex",
		"knowledge_id",
		"action_id",
	} {
		if !strings.Contains(sql, needle) {
			t.Fatalf("024_ingest_items.sql missing required clause %q", needle)
		}
	}
}

func TestIngestAEADDomainSeparation(t *testing.T) {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		t.Fatal(err)
	}
	st := &store{aead: aead}
	id := strings.Repeat("a", 32)
	if got, want := string(ingestBinding(42, id)), "webchat/ingest/v1/42/"+id; got != want {
		t.Fatalf("ingestBinding = %q, want %q", got, want)
	}
	p := ingestPayload{Title: "私密摘录", Excerpt: "不应明文落库的内容"}
	sealed, err := st.sealJSON(ingestBinding(42, id), p)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(sealed, []byte("不应明文落库")) {
		t.Fatal("ingest payload stored in plaintext")
	}
	var got ingestPayload
	if err := st.openJSON(ingestBinding(42, id), sealed, &got); err != nil {
		t.Fatalf("openJSON matching AAD: %v", err)
	}
	if got.Title != p.Title || got.Excerpt != p.Excerpt {
		t.Fatalf("roundtrip mismatch: %+v", got)
	}
	if err := st.openJSON(ingestBinding(43, id), sealed, &got); err == nil {
		t.Fatal("cross-owner AAD must fail")
	}
	if err := st.openJSON(knowledgeBinding(42, id), sealed, &got); err == nil {
		t.Fatal("cross-domain AAD must fail")
	}
}

func TestIngestParseSizeAndFormatLimits(t *testing.T) {
	// Multipart file at exact 2.5 MiB succeeds.
	okBytes := bytes.Repeat([]byte("a"), ingestMaxFileBytes)
	req := newMultipartIngestReq(t, map[string]string{
		"source_kind": "document",
		"title":       "大文本测试",
	}, "file", "notes.txt", "text/plain", okBytes)
	parsed, err := parseIngestRequest(req)
	if err != nil {
		t.Fatalf("expected 2.5MiB multipart file to parse, got %v", err)
	}
	if len(parsed.fileBytes) != ingestMaxFileBytes {
		t.Fatalf("len(fileBytes) = %d, want %d", len(parsed.fileBytes), ingestMaxFileBytes)
	}

	// Multipart file exceeding 2.5 MiB by 1 byte must be rejected.
	tooBigFile := bytes.Repeat([]byte("b"), ingestMaxFileBytes+1)
	req = newMultipartIngestReq(t, map[string]string{"source_kind": "document"}, "file", "big.txt", "text/plain", tooBigFile)
	if _, err := parseIngestRequest(req); !errors.Is(err, errInvalid) {
		t.Fatalf("expected errInvalid for >2.5MiB file, got %v", err)
	}

	// JSON base64 exceeding 2.5 MiB decoded must be rejected.
	b64TooBig := base64.StdEncoding.EncodeToString(tooBigFile)
	jsonBody, _ := json.Marshal(map[string]any{
		"source_kind":    "document",
		"filename":       "big.txt",
		"media_type":     "text/plain",
		"content_base64": b64TooBig,
	})
	jReq := httptest.NewRequest(http.MethodPost, "/v1/ingest", bytes.NewReader(jsonBody))
	jReq.Header.Set("Content-Type", "application/json")
	if _, err := parseIngestRequest(jReq); !errors.Is(err, errInvalid) {
		t.Fatalf("expected errInvalid for >2.5MiB base64 file, got %v", err)
	}

	// Unknown JSON field must be rejected.
	uReq := httptest.NewRequest(http.MethodPost, "/v1/ingest", strings.NewReader(`{"text":"hi","extra":1}`))
	uReq.Header.Set("Content-Type", "application/json")
	if _, err := parseIngestRequest(uReq); !errors.Is(err, errInvalid) {
		t.Fatalf("expected errInvalid for unknown JSON field, got %v", err)
	}

	// Long multibyte CJK title with Unicode Cf/line-separator must normalize cleanly within validConnectorLine(240).
	longCJK := strings.Repeat("中文标题", 40) + "\u2028\u200b尾注"
	cjkBody, _ := json.Marshal(map[string]any{"source_kind": "text", "title": longCJK, "text": "正文内容"})
	cjkReq := httptest.NewRequest(http.MethodPost, "/v1/ingest", bytes.NewReader(cjkBody))
	cjkReq.Header.Set("Content-Type", "application/json")
	parsedCJK, err := parseIngestRequest(cjkReq)
	if err != nil {
		t.Fatalf("parse long CJK title: %v", err)
	}
	if !validConnectorLine(parsedCJK.title, 240) {
		t.Fatalf("normalized CJK title fails validConnectorLine(240): len=%d title=%q", len(parsedCJK.title), parsedCJK.title)
	}

	// Overlong JSON URL and media_type (> ingestMaxShortBytes) must be rejected.
	longURLBody, _ := json.Marshal(map[string]any{
		"source_kind": "url",
		"url":         "https://example.com/" + strings.Repeat("a", ingestMaxShortBytes),
	})
	longURLReq := httptest.NewRequest(http.MethodPost, "/v1/ingest", bytes.NewReader(longURLBody))
	longURLReq.Header.Set("Content-Type", "application/json")
	if _, err := parseIngestRequest(longURLReq); !errors.Is(err, errInvalid) {
		t.Fatalf("expected errInvalid for overlong JSON URL, got %v", err)
	}
	longMTBody, _ := json.Marshal(map[string]any{
		"source_kind": "text",
		"text":        "hi",
		"media_type":  "text/plain; p=" + strings.Repeat("x", ingestMaxShortBytes),
	})
	longMTReq := httptest.NewRequest(http.MethodPost, "/v1/ingest", bytes.NewReader(longMTBody))
	longMTReq.Header.Set("Content-Type", "application/json")
	if _, err := parseIngestRequest(longMTReq); !errors.Is(err, errInvalid) {
		t.Fatalf("expected errInvalid for overlong JSON media_type, got %v", err)
	}

	// Multipart with exactly 16 parts succeeds; 17 parts fails.
	for _, tc := range []struct {
		parts   int
		wantErr bool
	}{
		{ingestMaxParts, false},
		{ingestMaxParts + 1, true},
	} {
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		for i := range tc.parts {
			if err := mw.WriteField("text", "part"); err != nil {
				t.Fatal(err)
			}
			_ = i
		}
		_ = mw.Close()
		pReq := httptest.NewRequest(http.MethodPost, "/v1/ingest", &buf)
		pReq.Header.Set("Content-Type", mw.FormDataContentType())
		_, err := parseIngestRequest(pReq)
		if tc.wantErr && !errors.Is(err, errInvalid) {
			t.Fatalf("parts=%d: want errInvalid, got %v", tc.parts, err)
		}
		if !tc.wantErr && err != nil {
			t.Fatalf("parts=%d: unexpected error %v", tc.parts, err)
		}
	}

	// Total body > 4 MiB must be rejected cleanly.
	hugeReq := httptest.NewRequest(http.MethodPost, "/v1/ingest", bytes.NewReader(bytes.Repeat([]byte(" "), ingestMaxBodyBytes+10)))
	hugeReq.Header.Set("Content-Type", "application/json")
	if _, err := parseIngestRequest(hugeReq); !errors.Is(err, errInvalid) {
		t.Fatalf("expected errInvalid for >4MiB JSON body, got %v", err)
	}
}

func TestIngestURLFetchAndLoginWallFallback(t *testing.T) {
	origClient := ingestFetchClient
	t.Cleanup(func() { ingestFetchClient = origClient })

	// 1. Successful public HTTPS fetch wraps content as untrusted external data.
	ingestFetchClient = &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"text/html; charset=utf-8"}},
				Body:       io.NopCloser(strings.NewReader(`<html><head><title>公开文章</title></head><body><main><p>这是公开网页正文内容。</p></main></body></html>`)),
				Request:    r,
			}, nil
		}),
	}
	rec, err := buildIngestRecord(context.Background(), parsedIngestRequest{
		sourceKind:    ingestKindURL,
		rawURL:        "https://example.com/article#section-2",
		saveKnowledge: true,
	})
	if err != nil {
		t.Fatalf("buildIngestRecord public URL: %v", err)
	}
	if rec.payload.FetchFallback {
		t.Fatal("expected FetchFallback=false on successful fetch")
	}
	if rec.payload.Title != "公开文章" || !strings.Contains(rec.payload.Excerpt, "公开网页正文内容") {
		t.Fatalf("unexpected payload: %+v", rec.payload)
	}
	if !strings.Contains(rec.knowledgeText, untrustedDataOpenTag) {
		t.Fatalf("knowledgeText must be wrapped as untrusted external data: %q", rec.knowledgeText)
	}

	// Fragment differences must produce identical deduplication SHA-256.
	rec2, err := buildIngestRecord(context.Background(), parsedIngestRequest{
		sourceKind:    ingestKindURL,
		rawURL:        "https://example.com/article#other",
		saveKnowledge: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if rec.sha256Hex != rec2.sha256Hex {
		t.Fatalf("expected identical sha256 across URL fragments: %s vs %s", rec.sha256Hex, rec2.sha256Hex)
	}

	// 2. Login-wall 403 falls back cleanly to client-provided title/text.
	ingestFetchClient = &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusForbidden,
				Header:     http.Header{"Content-Type": []string{"text/html"}},
				Body:       io.NopCloser(strings.NewReader("login required")),
				Request:    r,
			}, nil
		}),
	}
	fallbackRec, err := buildIngestRecord(context.Background(), parsedIngestRequest{
		sourceKind:    ingestKindURL,
		rawURL:        "https://example.com/protected-post",
		title:         "收藏的帖子标题",
		text:          "客户端分享面板带过来的摘要文本",
		saveKnowledge: true,
	})
	if err != nil {
		t.Fatalf("expected login-wall fallback to succeed, got %v", err)
	}
	if !fallbackRec.payload.FetchFallback || fallbackRec.payload.Title != "收藏的帖子标题" ||
		!strings.Contains(fallbackRec.payload.Excerpt, "分享面板带过来的摘要文本") {
		t.Fatalf("unexpected fallback payload: %+v", fallbackRec.payload)
	}

	// 3. Login-wall 403 with NO fallback title/text must fail.
	if _, err := buildIngestRecord(context.Background(), parsedIngestRequest{
		sourceKind: ingestKindURL,
		rawURL:     "https://example.com/protected-post",
	}); !errors.Is(err, errInvalid) {
		t.Fatalf("expected errInvalid when fetch fails without fallback, got %v", err)
	}

	// 4. SSRF blocked URL must NEVER fall back even when client provides title/text.
	if _, err := buildIngestRecord(context.Background(), parsedIngestRequest{
		sourceKind: ingestKindURL,
		rawURL:     "https://localhost/secret",
		title:      "sneaky fallback",
		text:       "should still be blocked",
	}); !errors.Is(err, errInvalid) {
		t.Fatalf("expected SSRF URL to be rejected despite fallback text, got %v", err)
	}

	// 5. SSRF redirect error from transport must also NEVER fall back.
	ingestFetchClient = &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return nil, errWebFetchRedirect
		}),
	}
	if _, err := buildIngestRecord(context.Background(), parsedIngestRequest{
		sourceKind: ingestKindURL,
		rawURL:     "https://example.com/bounce",
		title:      "sneaky redirect",
		text:       "must still reject",
	}); !errors.Is(err, errInvalid) {
		t.Fatalf("expected errWebFetchRedirect to reject despite fallback text, got %v", err)
	}

	// 6. Max-length URL (~4 KiB) + full multibyte excerpt must never truncate closing tag.
	maxURL := "https://example.com/" + strings.Repeat("p", ingestMaxShortBytes-len("https://example.com/"))
	fullCJK := strings.Repeat("这是一段多字节中文网页摘录内容。", 600)
	ingestFetchClient = &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"text/plain; charset=utf-8"}},
				Body:       io.NopCloser(strings.NewReader(fullCJK)),
				Request:    r,
			}, nil
		}),
	}
	boundedRec, err := buildIngestRecord(context.Background(), parsedIngestRequest{
		sourceKind:    ingestKindURL,
		rawURL:        maxURL,
		title:         strings.Repeat("长标题", 60),
		saveKnowledge: true,
	})
	if err != nil {
		t.Fatalf("max-length URL + multibyte excerpt failed: %v", err)
	}
	if len(boundedRec.knowledgeText) > fileTextLimit {
		t.Fatalf("knowledgeText exceeded fileTextLimit: %d > %d", len(boundedRec.knowledgeText), fileTextLimit)
	}
	if !strings.HasPrefix(boundedRec.knowledgeText, untrustedDataOpenTag) ||
		!strings.HasSuffix(boundedRec.knowledgeText, untrustedDataCloseTag) {
		t.Fatalf("untrusted wrapper broken: prefix=%v suffix=%v",
			strings.HasPrefix(boundedRec.knowledgeText, untrustedDataOpenTag),
			strings.HasSuffix(boundedRec.knowledgeText, untrustedDataCloseTag))
	}
	// Directly exercise wrapBoundedUntrustedData when raw excerpt alone exceeds fileTextLimit.
	forcedWrap := wrapBoundedUntrustedData(maxURL, strings.Repeat("长标题", 20), fullCJK, fileTextLimit)
	if len(forcedWrap) > fileTextLimit || !strings.HasSuffix(forcedWrap, untrustedDataCloseTag) {
		t.Fatalf("forced wrap violated bounds or closing tag: len=%d suffix=%v",
			len(forcedWrap), strings.HasSuffix(forcedWrap, untrustedDataCloseTag))
	}
}

func TestIngestReadDeadlineOverridesServerReadTimeout(t *testing.T) {
	// Proves http.NewResponseController(w).SetReadDeadline locally extends a tight
	// http.Server.ReadTimeout (mirroring cmd/webchat/main.go's 15s ReadTimeout).
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/ingest", func(w http.ResponseWriter, r *http.Request) {
		ctx := withIngestResponseWriter(r.Context(), w)
		extendIngestReadDeadline(ctx, nil)
		parsed, err := parseIngestRequest(r)
		if err != nil {
			reply(w, status(err), nil)
			return
		}
		reply(w, 200, map[string]string{"title": parsed.title, "kind": parsed.sourceKind})
	})

	srv := httptest.NewUnstartedServer(mux)
	srv.Config.ReadTimeout = 120 * time.Millisecond
	srv.Start()
	defer srv.Close()

	pr, pw := io.Pipe()
	go func() {
		defer pw.Close()
		_, _ = pw.Write([]byte(`{"source_kind":"text","title":"慢速上传",`))
		// Exceed the 120ms server ReadTimeout before finishing the request body.
		time.Sleep(240 * time.Millisecond)
		_, _ = pw.Write([]byte(`"text":"弱网环境下仍可完整上传"}`))
	}()

	req, err := http.NewRequest(http.MethodPost, srv.URL+"/v1/ingest", pr)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatalf("slow upload failed despite SetReadDeadline override: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
}

func TestIngestPostgresDedupeRLSAndConcurrency(t *testing.T) {
	dir := os.Getenv("WEBCHAT_TEST_SOCKET")
	if dir == "" {
		t.Skip("set WEBCHAT_TEST_SOCKET (via deploy/check-webchat.sh) to run isolated Postgres ingest test")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	dsn := "host=" + dir + " port=55179 sslmode=disable "
	admin, err := pgx.Connect(ctx, dsn+"user=postgres dbname=postgres")
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(ctx)
	var roleExists bool
	_ = admin.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM pg_roles WHERE rolname='pa_webchat')").Scan(&roleExists)
	if !roleExists {
		if _, err := admin.Exec(ctx, "CREATE ROLE pa_webchat LOGIN"); err != nil {
			t.Fatal(err)
		}
	}
	_, _ = admin.Exec(ctx, "DROP DATABASE IF EXISTS pa_webchat_ingest")
	if _, err := admin.Exec(ctx, "CREATE DATABASE pa_webchat_ingest"); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_, _ = admin.Exec(context.Background(), "DROP DATABASE IF EXISTS pa_webchat_ingest")
		if !roleExists {
			_, _ = admin.Exec(context.Background(), "DROP ROLE IF EXISTS pa_webchat")
		}
	}()

	adminDB, err := pgx.Connect(ctx, dsn+"user=postgres dbname=pa_webchat_ingest")
	if err != nil {
		t.Fatal(err)
	}
	defer adminDB.Close(ctx)
	if err := ApplyMigrations(ctx, adminDB); err != nil {
		t.Fatalf("ApplyMigrations: %v", err)
	}
	if err := ApplyMigrations(ctx, adminDB); err != nil {
		t.Fatalf("ApplyMigrations idempotency: %v", err)
	}

	var rlsOK bool
	if err := adminDB.QueryRow(ctx, `SELECT relrowsecurity AND relforcerowsecurity
		FROM pg_class WHERE oid='webchat.ingest_items'::regclass`).Scan(&rlsOK); err != nil || !rlsOK {
		t.Fatalf("expected ENABLE + FORCE RLS on webchat.ingest_items: ok=%v err=%v", rlsOK, err)
	}

	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	db, err := openStore(ctx, dsn+"user=pa_webchat dbname=pa_webchat_ingest pool_max_conns=4", key)
	if err != nil {
		t.Fatalf("openStore: %v", err)
	}
	defer db.db.Close()

	baseTime := time.Date(2027, 1, 2, 10, 0, 0, 0, time.UTC)
	rec, err := buildIngestRecord(ctx, parsedIngestRequest{
		sourceKind:    ingestKindOCR,
		title:         "航班截图",
		ocrText:       "CA1832 上海虹桥 14:20 起飞",
		saveKnowledge: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. First ingest inserts both ingest_item and linked knowledge_file.
	first, err := db.saveIngestItem(ctx, 101, rec, baseTime)
	if err != nil {
		t.Fatalf("first saveIngestItem: %v", err)
	}
	if first.Duplicate || first.KnowledgeID == "" {
		t.Fatalf("unexpected first item: %+v", first)
	}
	kFiles, err := db.knowledgeFiles(ctx, 101, first.KnowledgeID)
	if err != nil || len(kFiles) != 1 || !strings.Contains(kFiles[0].Text, "CA1832") {
		t.Fatalf("linked knowledge_file mismatch: files=%+v err=%v", kFiles, err)
	}

	// 2. Duplicate within 24h returns existing item without creating another row.
	dup, err := db.saveIngestItem(ctx, 101, rec, baseTime.Add(23*time.Hour))
	if err != nil {
		t.Fatalf("dup saveIngestItem: %v", err)
	}
	if !dup.Duplicate || dup.ID != first.ID || dup.KnowledgeID != first.KnowledgeID {
		t.Fatalf("expected 24h dedupe hit for %s, got %+v", first.ID, dup)
	}

	// 3. Cross-tenant RLS isolation: owner 202 cannot see owner 101's item and gets a fresh insert.
	otherList, err := db.listIngestItems(ctx, 202, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(otherList) != 0 {
		t.Fatalf("RLS leak: owner 202 saw %d items", len(otherList))
	}
	if _, err := db.listIngestItems(ctx, 202, first.ID); !errors.Is(err, errMissing) {
		t.Fatalf("expected errMissing for cross-owner lookup, got %v", err)
	}
	otherItem, err := db.saveIngestItem(ctx, 202, rec, baseTime.Add(time.Hour))
	if err != nil {
		t.Fatalf("owner 202 saveIngestItem: %v", err)
	}
	if otherItem.Duplicate || otherItem.ID == first.ID {
		t.Fatalf("owner 202 must not dedupe against owner 101: %+v", otherItem)
	}

	// 4. Past 24h window creates a fresh item.
	after24h, err := db.saveIngestItem(ctx, 101, rec, baseTime.Add(25*time.Hour))
	if err != nil {
		t.Fatalf("after 24h saveIngestItem: %v", err)
	}
	if after24h.Duplicate || after24h.ID == first.ID {
		t.Fatalf("expected new item after 24h window, got %+v", after24h)
	}

	// 5. Concurrent identical ingests produce exactly 1 created item and N-1 duplicates.
	concRec, err := buildIngestRecord(ctx, parsedIngestRequest{
		sourceKind:    ingestKindText,
		title:         "并发去重",
		text:          "同一时刻双发的内容",
		saveKnowledge: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	const workers = 6
	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		created int
		dups    int
		ids     = map[string]bool{}
	)
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			it, saveErr := db.saveIngestItem(ctx, 101, concRec, baseTime.Add(26*time.Hour))
			if saveErr != nil {
				t.Errorf("concurrent saveIngestItem: %v", saveErr)
				return
			}
			mu.Lock()
			ids[it.ID] = true
			if it.Duplicate {
				dups++
			} else {
				created++
			}
			mu.Unlock()
		}()
	}
	wg.Wait()
	if created != 1 || dups != workers-1 || len(ids) != 1 {
		t.Fatalf("concurrent dedupe failed: created=%d dups=%d uniqueIDs=%d", created, dups, len(ids))
	}

	// 6. Direct ingestAPI path (POST multipart -> GET list -> DELETE).
	srv := &server{store: db}
	mpReq := newMultipartIngestReq(t, map[string]string{
		"source_kind": "document",
		"title":       "会议纪要",
	}, "file", "minutes.txt", "text/plain", []byte("第一项决议：下周三发布。"))
	apiRes, err := srv.ingestAPI(ctx, db, 101, mpReq)
	if err != nil {
		t.Fatalf("ingestAPI POST multipart: %v", err)
	}
	createdItem, ok := apiRes.(ingestItem)
	if !ok || createdItem.ID == "" || createdItem.KnowledgeID == "" {
		t.Fatalf("unexpected ingestAPI POST result: %#v", apiRes)
	}
	getRes, err := srv.ingestAPI(ctx, db, 101, httptest.NewRequest(http.MethodGet, "/v1/ingest", nil))
	if err != nil {
		t.Fatalf("ingestAPI GET: %v", err)
	}
	listed, ok := getRes.([]ingestItem)
	found := false
	for _, it := range listed {
		if it.ID == createdItem.ID {
			found = true
			break
		}
	}
	if !ok || !found {
		t.Fatalf("expected created item %s in ingestAPI GET list: %#v", createdItem.ID, getRes)
	}
	getOneReq := httptest.NewRequest(http.MethodGet, "/v1/ingest/"+createdItem.ID, nil)
	getOneReq.SetPathValue("id", createdItem.ID)
	oneRes, err := srv.ingestAPI(ctx, db, 101, getOneReq)
	if err != nil {
		t.Fatalf("ingestAPI GET by id: %v", err)
	}
	if gotOne, ok := oneRes.(ingestItem); !ok || gotOne.ID != createdItem.ID {
		t.Fatalf("unexpected ingestAPI GET by id result: %#v", oneRes)
	}
	delReq := httptest.NewRequest(http.MethodDelete, "/v1/ingest/"+createdItem.ID, nil)
	delReq.SetPathValue("id", createdItem.ID)
	if _, err := srv.ingestAPI(ctx, db, 101, delReq); err != nil {
		t.Fatalf("ingestAPI DELETE: %v", err)
	}
}

func newMultipartIngestReq(t *testing.T, fields map[string]string, fileField, filename, contentType string, content []byte) *http.Request {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for k, v := range fields {
		if err := mw.WriteField(k, v); err != nil {
			t.Fatal(err)
		}
	}
	if fileField != "" {
		h := make(textproto.MIMEHeader)
		h.Set("Content-Disposition", `form-data; name="`+fileField+`"; filename="`+filename+`"`)
		if contentType != "" {
			h.Set("Content-Type", contentType)
		}
		pw, err := mw.CreatePart(h)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pw.Write(content); err != nil {
			t.Fatal(err)
		}
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/v1/ingest", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	return req
}

package webchat

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

const (
	ingestMaxBodyBytes    = 4 << 20    // 4 MiB total multipart or JSON body
	ingestMaxFileBytes    = 2560 << 10 // 2.5 MiB raw uploaded file limit
	ingestMaxFieldBytes   = 64 << 10   // 64 KiB for text/ocr fields
	ingestMaxShortBytes   = 4 << 10    // 4 KiB for metadata fields
	ingestMaxParts        = 16
	ingestReadDeadline    = 45 * time.Second
	ingestRequestTimeout  = 60 * time.Second
	ingestDedupeWindow    = 24 * time.Hour
	ingestCountLimit      = 200
	ingestExcerptMaxRunes = 4000
	ingestMaxPayloadBytes = 65536
)

const (
	ingestKindURL      = "url"
	ingestKindText     = "text"
	ingestKindOCR      = "ocr"
	ingestKindDocument = "document"
)

type ingestResponseWriterKey struct{}

// withIngestResponseWriter attaches the underlying ResponseWriter so ingestAPI
// can locally extend http.Server's 15s ReadTimeout to 45s via ResponseController.
func withIngestResponseWriter(ctx context.Context, w http.ResponseWriter) context.Context {
	if w == nil {
		return ctx
	}
	return context.WithValue(ctx, ingestResponseWriterKey{}, w)
}

func extendIngestReadDeadline(ctx context.Context, w http.ResponseWriter) {
	if w == nil && ctx != nil {
		w, _ = ctx.Value(ingestResponseWriterKey{}).(http.ResponseWriter)
	}
	if w == nil {
		return
	}
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(ingestReadDeadline))
}

// ingestFetchClient is swappable in tests; production uses the SSRF-hardened client.
var ingestFetchClient = safeWebFetchHTTPClient

// extractIngestDocument extracts safe UTF-8 text from an uploaded document.
// Swappable/extensible by later attachment extractor hooks (e.g. PDF/ICS).
var extractIngestDocument = defaultExtractIngestDocument

type ingestPayload struct {
	Title         string `json:"title"`
	SourceURL     string `json:"source_url,omitempty"`
	Excerpt       string `json:"excerpt"`
	Filename      string `json:"filename,omitempty"`
	MediaType     string `json:"media_type,omitempty"`
	FetchFallback bool   `json:"fetch_fallback,omitempty"`
	Untrusted     bool   `json:"untrusted,omitempty"`
}

type ingestItem struct {
	ID            string    `json:"id"`
	SourceKind    string    `json:"source_kind"`
	SHA256        string    `json:"sha256_hex"`
	Title         string    `json:"title"`
	SourceURL     string    `json:"source_url,omitempty"`
	Excerpt       string    `json:"excerpt,omitempty"`
	Filename      string    `json:"filename,omitempty"`
	MediaType     string    `json:"media_type,omitempty"`
	KnowledgeID   string    `json:"knowledge_id,omitempty"`
	ActionID      string    `json:"action_id,omitempty"`
	FetchFallback bool      `json:"fetch_fallback,omitempty"`
	Untrusted     bool      `json:"untrusted,omitempty"`
	Duplicate     bool      `json:"duplicate,omitempty"`
	CreatedAt     time.Time `json:"created_at"`
}

type ingestInput struct {
	SourceKind    string `json:"source_kind"`
	URL           string `json:"url"`
	Title         string `json:"title"`
	Text          string `json:"text"`
	OCRText       string `json:"ocr_text"`
	Filename      string `json:"filename"`
	MediaType     string `json:"media_type"`
	ContentBase64 string `json:"content_base64"`
	SaveKnowledge *bool  `json:"save_knowledge"`
}

type parsedIngestRequest struct {
	sourceKind    string
	rawURL        string
	title         string
	text          string
	ocrText       string
	filename      string
	mediaType     string
	fileBytes     []byte
	saveKnowledge bool
}

type ingestRecord struct {
	sourceKind    string
	sha256Hex     string
	payload       ingestPayload
	knowledgeText string
	saveKnowledge bool
}

func ingestBinding(owner int64, id string) []byte {
	return []byte(fmt.Sprintf("webchat/ingest/v1/%d/%s", owner, id))
}

// ingestHTTP exposes POST /v1/ingest with authenticated local ReadDeadline extension
// and 4MB MaxBytesReader protection.
func (s *server) ingestHTTP(w http.ResponseWriter, r *http.Request) {
	s.withOwner(func(w http.ResponseWriter, r *http.Request, owner int64) {
		st, ok := s.store.(*store)
		if !ok {
			reply(w, 503, nil)
			return
		}
		ctx, cancel := context.WithTimeout(withIngestResponseWriter(r.Context(), w), ingestRequestTimeout)
		defer cancel()
		r.Body = http.MaxBytesReader(w, r.Body, ingestMaxBodyBytes)
		data, err := s.ingestAPI(ctx, st, owner, r)
		if err != nil {
			reply(w, status(err), nil)
			return
		}
		if _, ok := data.(noContent); ok {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		reply(w, 200, data)
	})(w, r)
}

func (s *server) ingestAPI(ctx context.Context, st *store, owner int64, r *http.Request) (any, error) {
	extendIngestReadDeadline(ctx, nil)

	switch r.Method {
	case http.MethodGet:
		id := strings.TrimSpace(r.PathValue("id"))
		if id != "" && !validID.MatchString(id) {
			return nil, errInvalid
		}
		items, err := st.listIngestItems(ctx, owner, id)
		if err != nil {
			return nil, err
		}
		if id != "" {
			return items[0], nil
		}
		return items, nil

	case http.MethodDelete:
		id := strings.TrimSpace(r.PathValue("id"))
		if !validID.MatchString(id) {
			return nil, errInvalid
		}
		if err := st.deleteOwned(ctx, owner, id, "DELETE FROM webchat.ingest_items WHERE owner_id=$1 AND id=$2"); err != nil {
			return nil, err
		}
		return noContent{}, nil

	case http.MethodPost:
		parsed, err := parseIngestRequest(r)
		if err != nil {
			return nil, err
		}
		rec, err := buildIngestRecord(ctx, parsed)
		if err != nil {
			return nil, err
		}
		return st.saveIngestItem(ctx, owner, rec, time.Now().UTC())

	default:
		return nil, errMethod
	}
}

func parseIngestRequest(r *http.Request) (parsedIngestRequest, error) {
	media, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil {
		return parsedIngestRequest{}, errInvalid
	}
	switch media {
	case "application/json":
		return parseIngestJSON(r.Body)
	case "multipart/form-data":
		boundary := params["boundary"]
		if boundary == "" {
			return parsedIngestRequest{}, errInvalid
		}
		return parseIngestMultipart(r.Body, boundary)
	default:
		return parsedIngestRequest{}, errInvalid
	}
}

func parseIngestJSON(body io.Reader) (parsedIngestRequest, error) {
	raw, err := io.ReadAll(io.LimitReader(body, ingestMaxBodyBytes+1))
	if err != nil || len(raw) == 0 || len(raw) > ingestMaxBodyBytes {
		return parsedIngestRequest{}, errInvalid
	}
	var in ingestInput
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return parsedIngestRequest{}, errInvalid
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return parsedIngestRequest{}, errInvalid
	}

	var fileBytes []byte
	if b64 := strings.TrimSpace(in.ContentBase64); b64 != "" {
		maxEncoded := base64.StdEncoding.EncodedLen(ingestMaxFileBytes) + 1024
		if len(b64) > maxEncoded {
			return parsedIngestRequest{}, errInvalid
		}
		decoded, err := base64.StdEncoding.DecodeString(b64)
		if err != nil || len(decoded) == 0 || len(decoded) > ingestMaxFileBytes {
			return parsedIngestRequest{}, errInvalid
		}
		fileBytes = decoded
	}

	saveKnowledge := true
	if in.SaveKnowledge != nil {
		saveKnowledge = *in.SaveKnowledge
	}
	return normalizeParsedIngest(parsedIngestRequest{
		sourceKind:    in.SourceKind,
		rawURL:        in.URL,
		title:         in.Title,
		text:          in.Text,
		ocrText:       in.OCRText,
		filename:      in.Filename,
		mediaType:     in.MediaType,
		fileBytes:     fileBytes,
		saveKnowledge: saveKnowledge,
	})
}

type byteCapReader struct {
	r        io.Reader
	limit    int64
	read     int64
	exceeded bool
}

func (b *byteCapReader) Read(p []byte) (int, error) {
	if b.exceeded {
		return 0, errInvalid
	}
	rem := b.limit - b.read + 1
	if int64(len(p)) > rem {
		p = p[:rem]
	}
	n, err := b.r.Read(p)
	b.read += int64(n)
	if b.read > b.limit {
		b.exceeded = true
		return 0, errInvalid
	}
	return n, err
}

func parseIngestMultipart(body io.Reader, boundary string) (parsedIngestRequest, error) {
	capR := &byteCapReader{r: body, limit: ingestMaxBodyBytes}
	mr := multipart.NewReader(capR, boundary)
	out := parsedIngestRequest{saveKnowledge: true}
	var seenFile bool
	for parts := 0; ; parts++ {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil || capR.exceeded {
			return parsedIngestRequest{}, errInvalid
		}
		if parts >= ingestMaxParts {
			_ = part.Close()
			return parsedIngestRequest{}, errInvalid
		}
		name := strings.TrimSpace(part.FormName())
		switch name {
		case "file", "document":
			if seenFile {
				_ = part.Close()
				return parsedIngestRequest{}, errInvalid
			}
			seenFile = true
			raw, readErr := io.ReadAll(io.LimitReader(part, ingestMaxFileBytes+1))
			_ = part.Close()
			if readErr != nil || capR.exceeded || len(raw) == 0 || len(raw) > ingestMaxFileBytes {
				return parsedIngestRequest{}, errInvalid
			}
			out.fileBytes = raw
			if out.filename == "" {
				out.filename = part.FileName()
			}
			if out.mediaType == "" {
				out.mediaType = part.Header.Get("Content-Type")
			}
		case "text", "ocr_text":
			raw, readErr := io.ReadAll(io.LimitReader(part, ingestMaxFieldBytes+1))
			_ = part.Close()
			if readErr != nil || capR.exceeded || len(raw) > ingestMaxFieldBytes {
				return parsedIngestRequest{}, errInvalid
			}
			if name == "text" {
				out.text = string(raw)
			} else {
				out.ocrText = string(raw)
			}
		case "source_kind", "url", "title", "filename", "media_type", "save_knowledge":
			raw, readErr := io.ReadAll(io.LimitReader(part, ingestMaxShortBytes+1))
			_ = part.Close()
			if readErr != nil || capR.exceeded || len(raw) > ingestMaxShortBytes {
				return parsedIngestRequest{}, errInvalid
			}
			val := string(raw)
			switch name {
			case "source_kind":
				out.sourceKind = val
			case "url":
				out.rawURL = val
			case "title":
				out.title = val
			case "filename":
				out.filename = val
			case "media_type":
				out.mediaType = val
			case "save_knowledge":
				parsedBool, parseErr := strconv.ParseBool(strings.TrimSpace(val))
				if parseErr != nil {
					return parsedIngestRequest{}, errInvalid
				}
				out.saveKnowledge = parsedBool
			}
		default:
			_ = part.Close()
			return parsedIngestRequest{}, errInvalid
		}
	}
	if capR.exceeded {
		return parsedIngestRequest{}, errInvalid
	}
	return normalizeParsedIngest(out)
}

func normalizeParsedIngest(in parsedIngestRequest) (parsedIngestRequest, error) {
	in.sourceKind = strings.ToLower(strings.TrimSpace(in.sourceKind))
	in.rawURL = strings.TrimSpace(in.rawURL)
	if len(in.rawURL) > ingestMaxShortBytes || len(in.mediaType) > ingestMaxShortBytes {
		return parsedIngestRequest{}, errInvalid
	}
	in.title = sanitizeIngestLine(in.title, 200)
	in.filename = sanitizeIngestFilename(in.filename)
	in.mediaType = sanitizeIngestMediaType(in.mediaType)

	if len(in.text) > ingestMaxFieldBytes || len(in.ocrText) > ingestMaxFieldBytes {
		return parsedIngestRequest{}, errInvalid
	}
	if !utf8.ValidString(in.text) || strings.ContainsRune(in.text, 0) ||
		!utf8.ValidString(in.ocrText) || strings.ContainsRune(in.ocrText, 0) {
		return parsedIngestRequest{}, errInvalid
	}
	in.text = strings.TrimSpace(stripInvisibleRunes(in.text))
	in.ocrText = strings.TrimSpace(stripInvisibleRunes(in.ocrText))

	if in.sourceKind == "" {
		switch {
		case len(in.fileBytes) > 0:
			in.sourceKind = ingestKindDocument
		case in.ocrText != "":
			in.sourceKind = ingestKindOCR
		case in.rawURL != "":
			in.sourceKind = ingestKindURL
		default:
			in.sourceKind = ingestKindText
		}
	}
	switch in.sourceKind {
	case ingestKindURL, ingestKindText, ingestKindOCR, ingestKindDocument:
		return in, nil
	default:
		return parsedIngestRequest{}, errInvalid
	}
}

func buildIngestRecord(ctx context.Context, in parsedIngestRequest) (ingestRecord, error) {
	switch in.sourceKind {
	case ingestKindURL:
		return buildURLIngestRecord(ctx, in)
	case ingestKindText:
		return buildTextIngestRecord(in)
	case ingestKindOCR:
		return buildOCRIngestRecord(in)
	case ingestKindDocument:
		return buildDocumentIngestRecord(in)
	default:
		return ingestRecord{}, errInvalid
	}
}

func buildURLIngestRecord(ctx context.Context, in parsedIngestRequest) (ingestRecord, error) {
	u, err := validateSafeFetchURL(in.rawURL)
	if err != nil {
		return ingestRecord{}, errInvalid
	}
	normURL := normalizeAllowedURL(u.String())
	if normURL == "" {
		return ingestRecord{}, errInvalid
	}

	fallbackBody := joinNonEmpty("\n\n", in.text, in.ocrText)
	var (
		title         = in.title
		excerpt       string
		finalURL      = normURL
		fetchFallback bool
	)

	fetched, fetchErr := fetchSafeWebPageWithClient(ctx, ingestFetchClient, u.String())
	if fetchErr != nil {
		if errors.Is(fetchErr, errWebFetchBlocked) || errors.Is(fetchErr, errWebFetchRedirect) {
			return ingestRecord{}, errInvalid
		}
		if title == "" && fallbackBody == "" {
			return ingestRecord{}, errInvalid
		}
		fetchFallback = true
		if title == "" {
			title = sanitizeIngestLine(u.Hostname(), 200)
		}
		if title == "" {
			title = "网页摘录"
		}
		excerpt = fallbackBody
		if excerpt == "" {
			excerpt = title
		}
	} else {
		if fetched.URL != "" {
			normFinal := normalizeAllowedURL(fetched.URL)
			if normFinal == "" || len(normFinal) > ingestMaxShortBytes {
				return ingestRecord{}, errInvalid
			}
			finalURL = normFinal
		}
		if title == "" {
			title = sanitizeIngestLine(fetched.Title, 200)
		}
		if title == "" {
			title = sanitizeIngestLine(u.Hostname(), 200)
		}
		if title == "" {
			title = "网页摘录"
		}
		excerpt = joinNonEmpty("\n\n", fetched.Content, fallbackBody)
	}

	excerpt = clipIngestText(excerpt, ingestExcerptMaxRunes, 18<<10)
	if excerpt == "" {
		return ingestRecord{}, errInvalid
	}
	knowledgeText := wrapBoundedUntrustedData(finalURL, title, excerpt, fileTextLimit)
	return ingestRecord{
		sourceKind: ingestKindURL,
		sha256Hex:  ingestSHA256(ingestKindURL, []byte(normURL)),
		payload: ingestPayload{
			Title:         title,
			SourceURL:     finalURL,
			Excerpt:       excerpt,
			FetchFallback: fetchFallback,
			Untrusted:     true,
		},
		knowledgeText: knowledgeText,
		saveKnowledge: in.saveKnowledge,
	}, nil
}

func buildTextIngestRecord(in parsedIngestRequest) (ingestRecord, error) {
	body := joinNonEmpty("\n\n", in.text, in.ocrText)
	if body == "" {
		return ingestRecord{}, errInvalid
	}
	title := in.title
	if title == "" {
		title = deriveIngestTitle(body, "随手记录")
	}
	excerpt := clipIngestText(body, ingestExcerptMaxRunes, 18<<10)
	knowledgeText := clipUTF8Bytes(excerpt, fileTextLimit)
	return ingestRecord{
		sourceKind: ingestKindText,
		sha256Hex:  ingestSHA256(ingestKindText, []byte(body)),
		payload: ingestPayload{
			Title:   title,
			Excerpt: excerpt,
		},
		knowledgeText: knowledgeText,
		saveKnowledge: in.saveKnowledge,
	}, nil
}

func buildOCRIngestRecord(in parsedIngestRequest) (ingestRecord, error) {
	body := joinNonEmpty("\n\n", in.ocrText, in.text)
	if body == "" {
		return ingestRecord{}, errInvalid
	}
	title := in.title
	if title == "" {
		title = deriveIngestTitle(body, "截图文字摘录")
	}
	excerpt := clipIngestText(body, ingestExcerptMaxRunes, 18<<10)
	knowledgeText := wrapBoundedUntrustedData("ios-ocr", title, excerpt, fileTextLimit)
	return ingestRecord{
		sourceKind: ingestKindOCR,
		sha256Hex:  ingestSHA256(ingestKindOCR, []byte(body)),
		payload: ingestPayload{
			Title:     title,
			Excerpt:   excerpt,
			Untrusted: true,
		},
		knowledgeText: knowledgeText,
		saveKnowledge: in.saveKnowledge,
	}, nil
}

func buildDocumentIngestRecord(in parsedIngestRequest) (ingestRecord, error) {
	fallbackBody := joinNonEmpty("\n\n", in.text, in.ocrText)
	if len(in.fileBytes) == 0 && fallbackBody == "" {
		return ingestRecord{}, errInvalid
	}

	var (
		title     = in.title
		excerpt   string
		digestSrc []byte
	)
	if len(in.fileBytes) > 0 {
		digestSrc = in.fileBytes
		extractedTitle, extractedText, err := extractIngestDocument(in.filename, in.mediaType, in.fileBytes)
		if err != nil {
			if fallbackBody == "" {
				return ingestRecord{}, errInvalid
			}
			excerpt = fallbackBody
		} else {
			if title == "" {
				title = sanitizeIngestLine(extractedTitle, 200)
			}
			excerpt = joinNonEmpty("\n\n", extractedText, fallbackBody)
		}
	} else {
		digestSrc = []byte(fallbackBody)
		excerpt = fallbackBody
	}

	if title == "" {
		if in.filename != "" {
			title = sanitizeIngestLine(in.filename, 200)
		} else {
			title = deriveIngestTitle(excerpt, "投喂文档")
		}
	}
	excerpt = clipIngestText(excerpt, ingestExcerptMaxRunes, 18<<10)
	if excerpt == "" {
		return ingestRecord{}, errInvalid
	}
	sourceLabel := "document"
	if in.filename != "" {
		sourceLabel = "document:" + in.filename
	}
	knowledgeText := wrapBoundedUntrustedData(sourceLabel, title, excerpt, fileTextLimit)
	return ingestRecord{
		sourceKind: ingestKindDocument,
		sha256Hex:  ingestSHA256(ingestKindDocument, digestSrc),
		payload: ingestPayload{
			Title:     title,
			Excerpt:   excerpt,
			Filename:  in.filename,
			MediaType: in.mediaType,
			Untrusted: true,
		},
		knowledgeText: knowledgeText,
		saveKnowledge: in.saveKnowledge,
	}, nil
}

func defaultExtractIngestDocument(filename, mediaType string, raw []byte) (string, string, error) {
	if len(raw) == 0 || len(raw) > ingestMaxFileBytes {
		return "", "", errInvalid
	}
	media := strings.ToLower(mediaType)
	ext := strings.ToLower(filepath.Ext(filename))

	isHTML := media == "text/html" || media == "application/xhtml+xml" || ext == ".html" || ext == ".htm"
	if isHTML {
		if !utf8.Valid(raw) || bytes.IndexByte(raw, 0) >= 0 {
			return "", "", errInvalid
		}
		title, content, err := extractSafeHTMLPage(bytes.NewReader(raw), ingestExcerptMaxRunes, true)
		if err != nil {
			return "", "", err
		}
		return title, content, nil
	}

	isTextLike := strings.HasPrefix(media, "text/") ||
		media == "application/json" ||
		media == "application/ld+json" ||
		media == "application/xml" ||
		ext == ".txt" || ext == ".md" || ext == ".markdown" || ext == ".csv" || ext == ".ics" || ext == ".json"
	if !isTextLike {
		return "", "", errInvalid
	}
	if !utf8.Valid(raw) || bytes.IndexByte(raw, 0) >= 0 {
		return "", "", errInvalid
	}
	content := strings.TrimSpace(stripInvisibleRunes(string(raw)))
	if content == "" {
		return "", "", errInvalid
	}
	return filename, clipRunes(content, ingestExcerptMaxRunes), nil
}

func (s *store) saveIngestItem(ctx context.Context, owner int64, rec ingestRecord, now time.Time) (ingestItem, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	if !validConnectorLine(rec.payload.Title, 240) || strings.TrimSpace(rec.payload.Excerpt) == "" {
		return ingestItem{}, errInvalid
	}

	var result ingestItem
	err := s.scoped(ctx, owner, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1,0))", fmt.Sprintf("webchat/ingest/%d", owner)); err != nil {
			return err
		}
		cutoff := now.Add(-ingestDedupeWindow)
		var (
			existingID, existingKind, existingSHA, existingKID, existingAID string
			existingCreated                                                 time.Time
			existingSealed                                                  []byte
		)
		err := tx.QueryRow(ctx, `SELECT id, source_kind, sha256_hex, COALESCE(knowledge_id,''), COALESCE(action_id,''), created_at, payload
			FROM webchat.ingest_items
			WHERE owner_id=$1 AND sha256_hex=$2 AND created_at >= $3
			ORDER BY created_at DESC, id DESC
			LIMIT 1`, owner, rec.sha256Hex, cutoff).Scan(
			&existingID, &existingKind, &existingSHA, &existingKID, &existingAID, &existingCreated, &existingSealed,
		)
		if err == nil {
			var p ingestPayload
			if err := s.openJSON(ingestBinding(owner, existingID), existingSealed, &p); err != nil {
				return err
			}
			result = ingestItemFromRow(existingID, existingKind, existingSHA, existingKID, existingAID, existingCreated, p)
			result.Duplicate = true
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}

		var count int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM webchat.ingest_items WHERE owner_id=$1`, owner).Scan(&count); err != nil {
			return err
		}
		if count >= ingestCountLimit {
			return errConflict
		}

		var knowledgeID string
		if rec.saveKnowledge && rec.knowledgeText != "" && len(rec.knowledgeText) <= fileTextLimit &&
			utf8.ValidString(rec.knowledgeText) && !strings.ContainsRune(rec.knowledgeText, 0) {
			// Consistent lock order: webchat/ingest/<owner> before webchat/knowledge/<owner>.
			if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1,0))", fmt.Sprintf("webchat/knowledge/%d", owner)); err != nil {
				return err
			}
			kid := randomID()
			sealedK := s.aead.Seal(nil, nil, []byte(rec.payload.Title+"\x00"+rec.knowledgeText), knowledgeBinding(owner, kid))
			tag, err := tx.Exec(ctx, `INSERT INTO webchat.knowledge_files(owner_id,id,created_at,payload)
				SELECT $1,$2,$3,$4 WHERE (SELECT count(*) FROM webchat.knowledge_files WHERE owner_id=$1)<$5`,
				owner, kid, now, sealedK, fileCountLimit)
			if err != nil {
				return err
			}
			if tag.RowsAffected() == 1 {
				knowledgeID = kid
			}
		}

		id := randomID()
		sealed, err := s.sealJSON(ingestBinding(owner, id), rec.payload)
		if err != nil {
			return err
		}
		if len(sealed) > ingestMaxPayloadBytes {
			return errInvalid
		}
		var kidParam any
		if knowledgeID != "" {
			kidParam = knowledgeID
		}
		if _, err := tx.Exec(ctx, `INSERT INTO webchat.ingest_items
			(owner_id, id, source_kind, sha256_hex, knowledge_id, action_id, created_at, payload)
			VALUES ($1,$2,$3,$4,$5,NULL,$6,$7)`,
			owner, id, rec.sourceKind, rec.sha256Hex, kidParam, now, sealed); err != nil {
			return err
		}
		result = ingestItemFromRow(id, rec.sourceKind, rec.sha256Hex, knowledgeID, "", now, rec.payload)
		return nil
	})
	return result, err
}

func (s *store) listIngestItems(ctx context.Context, owner int64, id string) ([]ingestItem, error) {
	items, err := ownerRows(ctx, s, owner, `SELECT id, source_kind, sha256_hex, COALESCE(knowledge_id,''), COALESCE(action_id,''), created_at, payload
		FROM webchat.ingest_items
		WHERE owner_id=$1 AND ($2='' OR id=$2)
		ORDER BY created_at DESC, id DESC
		LIMIT 50`, func(row pgx.CollectableRow) (ingestItem, error) {
		var (
			itemID, kind, sha, kid, aid string
			created                     time.Time
			sealed                      []byte
		)
		if err := row.Scan(&itemID, &kind, &sha, &kid, &aid, &created, &sealed); err != nil {
			return ingestItem{}, err
		}
		var p ingestPayload
		if err := s.openJSON(ingestBinding(owner, itemID), sealed, &p); err != nil {
			return ingestItem{}, err
		}
		return ingestItemFromRow(itemID, kind, sha, kid, aid, created, p), nil
	}, id)
	if err == nil && id != "" && len(items) == 0 {
		return nil, errMissing
	}
	return items, err
}

func ingestItemFromRow(id, kind, sha, kid, aid string, created time.Time, p ingestPayload) ingestItem {
	return ingestItem{
		ID:            id,
		SourceKind:    kind,
		SHA256:        sha,
		Title:         p.Title,
		SourceURL:     p.SourceURL,
		Excerpt:       p.Excerpt,
		Filename:      p.Filename,
		MediaType:     p.MediaType,
		KnowledgeID:   kid,
		ActionID:      aid,
		FetchFallback: p.FetchFallback,
		Untrusted:     p.Untrusted,
		CreatedAt:     created,
	}
}

func ingestSHA256(kind string, data []byte) string {
	h := sha256.New()
	_, _ = h.Write([]byte(kind))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write(data)
	return hex.EncodeToString(h.Sum(nil))
}

func sanitizeIngestLine(s string, maxBytes int) string {
	s = stripInvisibleRunes(s)
	var b strings.Builder
	b.Grow(len(s))
	lastSpace := true
	for _, r := range s {
		if r == 0 || unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == '\u2028' || r == '\u2029' {
			if !lastSpace {
				b.WriteByte(' ')
				lastSpace = true
			}
			continue
		}
		if unicode.IsSpace(r) {
			if !lastSpace {
				b.WriteByte(' ')
				lastSpace = true
			}
			continue
		}
		b.WriteRune(r)
		lastSpace = false
	}
	return clipUTF8Bytes(strings.TrimSpace(b.String()), maxBytes)
}

func sanitizeIngestFilename(name string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		return ""
	}
	name = filepath.Base(strings.ReplaceAll(name, "\\", "/"))
	if name == "." || name == "/" || name == ".." {
		return ""
	}
	return sanitizeIngestLine(name, 120)
}

func sanitizeIngestMediaType(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	media, _, err := mime.ParseMediaType(raw)
	if err != nil {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(media))
}

func deriveIngestTitle(body, fallback string) string {
	for _, line := range strings.Split(body, "\n") {
		if clean := sanitizeIngestLine(line, 80); clean != "" {
			return clean
		}
	}
	return fallback
}

func joinNonEmpty(sep string, parts ...string) string {
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return strings.Join(out, sep)
}

func clipIngestText(s string, maxRunes, maxBytes int) string {
	s = strings.TrimSpace(stripInvisibleRunes(s))
	s = clipRunes(s, maxRunes)
	return clipUTF8Bytes(s, maxBytes)
}

func wrapBoundedUntrustedData(source, title, excerpt string, maxBytes int) string {
	overhead := len(wrapUntrustedExternalData(source, title, ""))
	if overhead >= maxBytes {
		source = clipUTF8Bytes(source, 512)
		title = clipUTF8Bytes(title, 200)
		overhead = len(wrapUntrustedExternalData(source, title, ""))
	}
	budget := maxBytes - overhead
	if budget < 0 {
		budget = 0
	}
	clipped := clipUTF8Bytes(excerpt, budget)
	return wrapUntrustedExternalData(source, title, clipped)
}

func clipUTF8Bytes(s string, limit int) string {
	if limit <= 0 || len(s) <= limit {
		return s
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return strings.TrimSpace(s[:cut])
}

package webchat

import (
	"bytes"
	"compress/zlib"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	gmail "google.golang.org/api/gmail/v1"
	"google.golang.org/api/option"
)

func buildTestPDF(t *testing.T, pages []string, flate bool, title string) []byte {
	t.Helper()
	var buf bytes.Buffer
	buf.WriteString("%PDF-1.4\n")
	if title != "" {
		buf.WriteString("1 0 obj\n<< /Title (" + title + ") >>\nendobj\n")
	}
	objNum := 2
	for _, pageText := range pages {
		buf.WriteString(fmt.Sprintf("%d 0 obj\n<< /Type /Page >>\nendobj\n", objNum))
		objNum++
		content := fmt.Sprintf("BT\n/F1 12 Tf\n(%s) Tj\nET\n", pageText)
		var streamData []byte
		filter := ""
		if flate {
			var zb bytes.Buffer
			zw := zlib.NewWriter(&zb)
			if _, err := zw.Write([]byte(content)); err != nil {
				t.Fatal(err)
			}
			if err := zw.Close(); err != nil {
				t.Fatal(err)
			}
			streamData = zb.Bytes()
			filter = " /Filter /FlateDecode"
		} else {
			streamData = []byte(content)
		}
		buf.WriteString(fmt.Sprintf("%d 0 obj\n<< /Length %d%s >>\nstream\n", objNum, len(streamData), filter))
		buf.Write(streamData)
		buf.WriteString("\nendstream\nendobj\n")
		objNum++
	}
	buf.WriteString("%%EOF\n")
	return buf.Bytes()
}

func TestAttachmentExtractPDFCompressedAndCMap(t *testing.T) {
	// 1. FlateDecode compressed PDF with literal text and title.
	pdfBytes := buildTestPDF(t, []string{"Quarterly Budget Summary", "Approved travel limit: 12000"}, true, "Budget Report")
	got, err := extractSafeAttachment("report.pdf", "application/pdf", pdfBytes)
	if err != nil {
		t.Fatalf("extractSafeAttachment Flate PDF: %v", err)
	}
	if got.Title != "Budget Report" {
		t.Fatalf("Title = %q, want Budget Report", got.Title)
	}
	if !strings.Contains(got.Excerpt, "Quarterly Budget Summary") || !strings.Contains(got.Excerpt, "Approved travel limit: 12000") {
		t.Fatalf("unexpected PDF excerpt: %q", got.Excerpt)
	}
	if got.PagesRead != 2 || got.Truncated {
		t.Fatalf("PagesRead=%d Truncated=%v, want 2/false", got.PagesRead, got.Truncated)
	}

	// 2. PDF with ToUnicode CMap for CJK hex strings.
	var cmapBuf bytes.Buffer
	cmapBuf.WriteString("%PDF-1.4\n")
	cmapStream := "begincmap\n2 beginbfchar\n<0001> <6D4B>\n<0002> <8BD5>\nendbfchar\nendcmap\n"
	cmapBuf.WriteString(fmt.Sprintf("2 0 obj\n<< /Length %d >>\nstream\n%s\nendstream\nendobj\n", len(cmapStream), cmapStream))
	contentStream := "BT\n[<0001> -200 <0002>] TJ\nET\n"
	cmapBuf.WriteString(fmt.Sprintf("3 0 obj\n<< /Type /Page >>\nendobj\n4 0 obj\n<< /Length %d >>\nstream\n%s\nendstream\nendobj\n%%%%EOF\n", len(contentStream), contentStream))
	cjkRes, err := extractSafeAttachment("cjk.pdf", "application/pdf", cmapBuf.Bytes())
	if err != nil {
		t.Fatalf("extractSafeAttachment CMap PDF: %v", err)
	}
	if !strings.Contains(cjkRes.Excerpt, "测 试") {
		t.Fatalf("expected CMap decoded CJK text, got %q", cjkRes.Excerpt)
	}

	// 3. Encrypted PDF must be rejected cleanly.
	encPDF := []byte("%PDF-1.7\n1 0 obj\n<< /Encrypt 2 0 R >>\nendobj\n%%EOF\n")
	if _, err := extractSafeAttachment("locked.pdf", "application/pdf", encPDF); !errors.Is(err, errAttachmentUnsupported) {
		t.Fatalf("expected errAttachmentUnsupported for encrypted PDF, got %v", err)
	}
}

func TestAttachmentExtractPDFFlateBombDefense(t *testing.T) {
	// Single-stream Flate bomb: 17 MiB zeros compresses to ~17 KiB raw (well under 2.5 MiB)
	// but exceeds the 16 MiB decompression limit.
	var zb bytes.Buffer
	zw := zlib.NewWriter(&zb)
	chunk := make([]byte, 1<<20)
	for range 17 {
		if _, err := zw.Write(chunk); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	compressed := zb.Bytes()
	if len(compressed) > 100<<10 {
		t.Fatalf("unexpected compressed bomb size: %d", len(compressed))
	}

	var pdf bytes.Buffer
	pdf.WriteString("%PDF-1.4\n1 0 obj\n<< /Type /Page >>\nendobj\n")
	pdf.WriteString(fmt.Sprintf("2 0 obj\n<< /Length %d /Filter /FlateDecode >>\nstream\n", len(compressed)))
	pdf.Write(compressed)
	pdf.WriteString("\nendstream\nendobj\n%%EOF\n")

	if _, err := extractSafeAttachment("bomb.pdf", "application/pdf", pdf.Bytes()); !errors.Is(err, errAttachmentTooLarge) {
		t.Fatalf("single-stream Flate bomb must return errAttachmentTooLarge, got %v", err)
	}

	// Cumulative multi-stream Flate bomb: 5 streams x 4 MiB = 20 MiB > 16 MiB cap.
	var zb4 bytes.Buffer
	zw4 := zlib.NewWriter(&zb4)
	for range 4 {
		if _, err := zw4.Write(chunk); err != nil {
			t.Fatal(err)
		}
	}
	_ = zw4.Close()
	c4 := zb4.Bytes()
	var multi bytes.Buffer
	multi.WriteString("%PDF-1.4\n")
	for i := range 5 {
		multi.WriteString(fmt.Sprintf("%d 0 obj\n<< /Length %d /Filter [/FlateDecode] >>\nstream\n", i+1, len(c4)))
		multi.Write(c4)
		multi.WriteString("\nendstream\nendobj\n")
	}
	multi.WriteString("%%EOF\n")
	if _, err := extractSafeAttachment("multi-bomb.pdf", "application/pdf", multi.Bytes()); !errors.Is(err, errAttachmentTooLarge) {
		t.Fatalf("multi-stream Flate bomb must return errAttachmentTooLarge, got %v", err)
	}

	// Truncated multi-stream Flate bomb: 5 truncated streams (each decompressing 4 MiB
	// before EOF/checksum failure) must still count toward the 16 MiB cap and fail.
	trunc4 := c4[:len(c4)-6]
	var truncMulti bytes.Buffer
	truncMulti.WriteString("%PDF-1.4\n")
	for i := range 5 {
		truncMulti.WriteString(fmt.Sprintf("%d 0 obj\n<< /Length %d /Filter /FlateDecode >>\nstream\n", i+1, len(trunc4)))
		truncMulti.Write(trunc4)
		truncMulti.WriteString("\nendstream\nendobj\n")
	}
	truncMulti.WriteString("%%EOF\n")
	if _, err := extractSafeAttachment("trunc-bomb.pdf", "application/pdf", truncMulti.Bytes()); !errors.Is(err, errAttachmentTooLarge) {
		t.Fatalf("truncated multi-stream Flate bomb must return errAttachmentTooLarge, got %v", err)
	}
}

func TestAttachmentExtractPDFNestedDictAndTrailingLFChecksum(t *testing.T) {
	// 1. Nested << ... >> inside stream dictionary (/DecodeParms << ... >>) must preserve
	// outer /Filter /FlateDecode and outer /Subtype /Image skip rules.
	makeFlate := func(content string) []byte {
		var zb bytes.Buffer
		zw := zlib.NewWriter(&zb)
		_, _ = zw.Write([]byte(content))
		_ = zw.Close()
		return zb.Bytes()
	}
	textStream := makeFlate("BT\n/F1 12 Tf\n(Nested Dict OK) Tj\nET\n")
	fakeImgStream := makeFlate("BT\n/F1 12 Tf\n(Image Should Be Skipped) Tj\nET\n")
	var pdf bytes.Buffer
	pdf.WriteString("%PDF-1.4\n1 0 obj\n<< /Type /Page >>\nendobj\n")
	pdf.WriteString(fmt.Sprintf("2 0 obj\n<< /Subtype /Image /Filter /FlateDecode /DecodeParms << /Columns 16 /Colors 3 >> /Length %d >>\nstream\n", len(fakeImgStream)))
	pdf.Write(fakeImgStream)
	pdf.WriteString("\nendstream\nendobj\n")
	pdf.WriteString(fmt.Sprintf("3 0 obj\n<< /Filter /FlateDecode /DecodeParms << /Predictor 1 >> /Length %d >>\nstream\n", len(textStream)))
	pdf.Write(textStream)
	pdf.WriteString("\nendstream\nendobj\n%%EOF\n")

	res, err := extractSafeAttachment("nested.pdf", "application/pdf", pdf.Bytes())
	if err != nil {
		t.Fatalf("nested dict PDF failed: %v", err)
	}
	if !strings.Contains(res.Excerpt, "Nested Dict OK") {
		t.Fatalf("missing nested dict text: %q", res.Excerpt)
	}
	if strings.Contains(res.Excerpt, "Image Should Be Skipped") {
		t.Fatalf("image stream with nested DecodeParms was not skipped: %q", res.Excerpt)
	}

	// 2. Flate stream whose Adler-32 checksum ends with 0x0A ('\n') followed by "\nendstream"
	// must NOT have its final checksum byte stripped by endstream EOL trimming.
	var lfStream []byte
	var lfMarker string
	for n := 0; n < 2048; n++ {
		marker := fmt.Sprintf("CHECKSUM_LF_CASE_%d", n)
		compressed := makeFlate(fmt.Sprintf("BT\n(%s) Tj\nET\n", marker))
		if len(compressed) > 0 && compressed[len(compressed)-1] == '\n' {
			lfStream = compressed
			lfMarker = marker
			break
		}
	}
	if len(lfStream) == 0 {
		t.Fatal("failed to synthesize zlib stream ending with 0x0A")
	}
	var lfPDF bytes.Buffer
	lfPDF.WriteString("%PDF-1.4\n1 0 obj\n<< /Type /Page >>\nendobj\n")
	lfPDF.WriteString(fmt.Sprintf("2 0 obj\n<< /Length %d /Filter /FlateDecode >>\nstream\n", len(lfStream)))
	lfPDF.Write(lfStream)
	lfPDF.WriteString("\nendstream\nendobj\n%%EOF\n")
	lfRes, err := extractSafeAttachment("trailing-lf.pdf", "application/pdf", lfPDF.Bytes())
	if err != nil {
		t.Fatalf("PDF with 0x0A trailing Adler-32 byte failed: %v", err)
	}
	if !strings.Contains(lfRes.Excerpt, lfMarker) {
		t.Fatalf("missing text from 0x0A-checksum stream: got %q want %q", lfRes.Excerpt, lfMarker)
	}
}

func TestAttachmentExtractPDFPageLimit30(t *testing.T) {
	pages := make([]string, 35)
	for i := range pages {
		pages[i] = fmt.Sprintf("MARKER_PAGE_%02d", i+1)
	}
	pdfBytes := buildTestPDF(t, pages, false, "Long Manual")
	got, err := extractSafeAttachment("manual.pdf", "application/pdf", pdfBytes)
	if err != nil {
		t.Fatalf("extractSafeAttachment 35-page PDF: %v", err)
	}
	if !got.Truncated || got.PagesRead != 30 {
		t.Fatalf("PagesRead=%d Truncated=%v, want 30/true", got.PagesRead, got.Truncated)
	}
	if !strings.Contains(got.Excerpt, "MARKER_PAGE_01") || !strings.Contains(got.Excerpt, "MARKER_PAGE_30") {
		t.Fatalf("missing expected pages 1..30 in excerpt: %q", got.Excerpt)
	}
	if strings.Contains(got.Excerpt, "MARKER_PAGE_31") || strings.Contains(got.Excerpt, "MARKER_PAGE_35") {
		t.Fatalf("pages beyond 30 must not be extracted: %q", got.Excerpt)
	}
}

func TestAttachmentExtractICSCSVAndIngestHook(t *testing.T) {
	ics := strings.Join([]string{
		"BEGIN:VCALENDAR",
		"VERSION:2.0",
		"BEGIN:VEVENT",
		"SUMMARY:项目评审\\, 第二阶段",
		"DTSTART:20270105T090000Z",
		"DTEND:20270105T100000Z",
		"LOCATION:会议室 A",
		"DESCRIPTION:请提前准备",
		" 方案与测试报告\\n附带指标",
		"END:VEVENT",
		"END:VCALENDAR",
	}, "\r\n")
	icsRes, err := extractSafeAttachment("invite.ics", "text/calendar", []byte(ics))
	if err != nil {
		t.Fatalf("extractSafeAttachment ICS: %v", err)
	}
	if icsRes.Title != "项目评审, 第二阶段" {
		t.Fatalf("ICS Title = %q", icsRes.Title)
	}
	if !strings.Contains(icsRes.Excerpt, "请提前准备方案与测试报告") || !strings.Contains(icsRes.Excerpt, "会议室 A") {
		t.Fatalf("unexpected ICS excerpt: %q", icsRes.Excerpt)
	}

	csvData := "Date,Category,Amount\n2027-01-02,Travel,420.50\n2027-01-03,Meal,88.00\n"
	csvRes, err := extractSafeAttachment("expenses.csv", "text/csv", []byte(csvData))
	if err != nil {
		t.Fatalf("extractSafeAttachment CSV: %v", err)
	}
	if !strings.Contains(csvRes.Excerpt, "2027-01-02 | Travel | 420.50") {
		t.Fatalf("unexpected CSV excerpt: %q", csvRes.Excerpt)
	}

	// Verify T2.4 ingest document hook automatically uses the PDF extractor and wraps untrusted data.
	pdfBytes := buildTestPDF(t, []string{"Ingested Invoice 9800 RMB"}, true, "Invoice")
	rec, err := buildIngestRecord(context.Background(), parsedIngestRequest{
		sourceKind:    ingestKindDocument,
		filename:      "invoice.pdf",
		mediaType:     "application/pdf",
		fileBytes:     pdfBytes,
		saveKnowledge: true,
	})
	if err != nil {
		t.Fatalf("buildIngestRecord PDF via T2.6 hook: %v", err)
	}
	if !strings.Contains(rec.payload.Excerpt, "Ingested Invoice 9800 RMB") {
		t.Fatalf("ingest PDF excerpt mismatch: %+v", rec.payload)
	}
	if !strings.HasPrefix(rec.knowledgeText, untrustedDataOpenTag) || !strings.HasSuffix(rec.knowledgeText, untrustedDataCloseTag) {
		t.Fatalf("ingest PDF knowledgeText missing untrusted wrapper: %q", rec.knowledgeText)
	}
}

func TestGmailAttachmentListReadAndTaint(t *testing.T) {
	pdfBytes := buildTestPDF(t, []string{"Flight Confirmation MU5101"}, true, "Itinerary")
	encodedPDF := base64.URLEncoding.EncodeToString(pdfBytes)
	const (
		msgID      = "18c1a2b3c4d5e6f7"
		attID      = "ANGjdJ8-valid_attachment_id"
		oversizeID = "ANGjdJ8-too_large_attachment"
	)

	var downloadedOversize bool
	httpClient := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			switch {
			case strings.Contains(r.URL.Path, "/attachments/"+attID):
				body, _ := json.Marshal(map[string]any{"size": len(pdfBytes), "data": encodedPDF})
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(bytes.NewReader(body)),
					Request:    r,
				}, nil
			case strings.Contains(r.URL.Path, "/attachments/"+oversizeID):
				downloadedOversize = true
				return &http.Response{
					StatusCode: http.StatusInternalServerError,
					Body:       io.NopCloser(strings.NewReader("should not download")),
					Request:    r,
				}, nil
			case strings.HasSuffix(r.URL.Path, "/messages/"+msgID):
				msg := map[string]any{
					"id":       msgID,
					"threadId": "t1",
					"snippet":  "Your itinerary is attached",
					"payload": map[string]any{
						"mimeType": "multipart/mixed",
						"headers": []map[string]string{
							{"name": "From", "value": "airline@example.com"},
							{"name": "Subject", "value": "Flight Itinerary"},
						},
						"parts": []map[string]any{
							{
								"mimeType": "text/plain",
								"body":     map[string]any{"data": base64.URLEncoding.EncodeToString([]byte("See attached PDF."))},
							},
							{
								"filename": "itinerary.pdf",
								"mimeType": "application/pdf",
								"body":     map[string]any{"attachmentId": attID, "size": len(pdfBytes)},
							},
							{
								"filename": "huge.pdf",
								"mimeType": "application/pdf",
								"body":     map[string]any{"attachmentId": oversizeID, "size": attachmentMaxRawBytes + 1},
							},
						},
					},
				}
				body, _ := json.Marshal(msg)
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(bytes.NewReader(body)),
					Request:    r,
				}, nil
			default:
				return &http.Response{
					StatusCode: http.StatusNotFound,
					Body:       io.NopCloser(strings.NewReader("{}")),
					Request:    r,
				}, nil
			}
		}),
	}

	svc, err := gmail.NewService(context.Background(), option.WithHTTPClient(httpClient), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	box := mailbox{api: svc}

	// 1. mailbox.get(..., full=true) exposes attachment metadata.
	row, err := box.get(context.Background(), msgID, true)
	if err != nil {
		t.Fatalf("mailbox.get full: %v", err)
	}
	if len(row.Attachments) != 2 || row.Attachments[0].ID != attID || row.Attachments[0].Filename != "itinerary.pdf" {
		t.Fatalf("unexpected row.Attachments: %+v", row.Attachments)
	}

	// 2. Reading valid PDF attachment extracts text cleanly.
	att, err := box.readAttachment(context.Background(), msgID, attID)
	if err != nil {
		t.Fatalf("mailbox.readAttachment: %v", err)
	}
	if !strings.Contains(att.Excerpt, "Flight Confirmation MU5101") {
		t.Fatalf("unexpected attachment excerpt: %+v", att)
	}

	// 3. Oversize attachment is rejected BEFORE downloading attachment bytes.
	if _, err := box.readAttachment(context.Background(), msgID, oversizeID); !errors.Is(err, errAttachmentTooLarge) {
		t.Fatalf("expected errAttachmentTooLarge for >2.5MB attachment, got %v", err)
	}
	if downloadedOversize {
		t.Fatal("oversize attachment must be rejected before fetching attachment payload")
	}

	// 4. Unknown attachment ID not belonging to message is rejected with errMissing.
	if _, err := box.readAttachment(context.Background(), msgID, "ANGjdJ8-not_in_message"); !errors.Is(err, errMissing) {
		t.Fatalf("expected errMissing for foreign attachment ID, got %v", err)
	}

	// 5. Exercise real runGmailAttachmentRead tool execution path to verify taint, sensitiveRead, and wrapper.
	ctx, st := withTurnTaintTracker(context.Background())
	wrapped, err := runGmailAttachmentRead(ctx, ctx, box, msgID, attID)
	if err != nil {
		t.Fatalf("runGmailAttachmentRead: %v", err)
	}
	if !st.tainted.Load() || !st.sensitiveRead.Load() {
		t.Fatal("expected runGmailAttachmentRead to mark turn taint and sensitiveRead")
	}
	if !strings.HasPrefix(wrapped, untrustedDataOpenTag) || !strings.HasSuffix(wrapped, untrustedDataCloseTag) {
		t.Fatalf("wrapped attachment missing untrusted tags: %q", wrapped)
	}
	if !strings.Contains(wrapped, "Flight Confirmation MU5101") {
		t.Fatalf("wrapped attachment missing extracted PDF text: %q", wrapped)
	}
}

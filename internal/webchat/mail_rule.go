package webchat

import (
	"context"
	"errors"
	"net/http"
	"net/mail"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

// mailRuleRow is one owner correction to the heuristic Gmail triage. Sender
// rules pin an address; keyword rules match subject/sender/snippet text.
type mailRuleRow struct {
	ID       string    `json:"id"`
	Match    string    `json:"match"`
	Value    string    `json:"value"`
	Category string    `json:"category"`
	Created  time.Time `json:"created_at"`
}

// mailCategories mirrors the CHECK constraint and digestCategoryOrder.
var mailCategories = map[string]bool{
	"求职": true, "工作": true, "财务": true, "出行": true, "安全": true,
	"个人": true, "资讯": true, "社交": true, "论坛": true, "推广": true, "其他": true,
}

const mailRuleLimit = 100

func (s *store) mailRules(ctx context.Context, owner int64) ([]mailRuleRow, error) {
	out := []mailRuleRow{}
	err := s.scoped(ctx, owner, func(tx pgx.Tx) error {
		// Oldest first: applyMailRules lets the newest correction win.
		rows, err := tx.Query(ctx, "SELECT id,match,value,category,created_at FROM webchat.mail_rules WHERE owner_id=$1 ORDER BY created_at LIMIT 200", owner)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r mailRuleRow
			if err := rows.Scan(&r.ID, &r.Match, &r.Value, &r.Category, &r.Created); err != nil {
				return err
			}
			out = append(out, r)
		}
		return rows.Err()
	})
	return out, err
}

func (s *store) addMailRule(ctx context.Context, owner int64, match, value, category string) (mailRuleRow, error) {
	var r mailRuleRow
	err := s.scoped(ctx, owner, func(tx pgx.Tx) error {
		var n int
		if err := tx.QueryRow(ctx, "SELECT count(*) FROM webchat.mail_rules WHERE owner_id=$1", owner).Scan(&n); err != nil {
			return err
		}
		if n >= mailRuleLimit {
			return errors.New("mail rule limit reached")
		}
		r = mailRuleRow{ID: randomID(), Match: match, Value: value, Category: category}
		return tx.QueryRow(ctx, `INSERT INTO webchat.mail_rules(owner_id,id,match,value,category)
			VALUES($1,$2,$3,$4,$5) RETURNING created_at`, owner, r.ID, match, value, category).Scan(&r.Created)
	})
	return r, err
}

func (s *store) removeMailRule(ctx context.Context, owner int64, id string) error {
	return s.scoped(ctx, owner, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, "DELETE FROM webchat.mail_rules WHERE owner_id=$1 AND id=$2", owner, id)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return errMissing
		}
		return nil
	})
}

// senderAddress extracts a bare addr-spec from a From header for sender rules.
func senderAddress(from string) string {
	if a, err := mail.ParseAddress(strings.TrimSpace(from)); err == nil {
		return strings.ToLower(a.Address)
	}
	return strings.ToLower(strings.TrimSpace(from))
}

// applyMailRules returns the corrected category when a rule matches, else the
// heuristic category unchanged. Sender rules compare the parsed From address;
// keyword rules are case-insensitive substring matches on subject/sender/
// snippet. Later rules win so the newest correction takes precedence.
func applyMailRules(rules []mailRuleRow, from, subject, snippet, category string) string {
	addr := senderAddress(from)
	text := strings.ToLower(subject + " " + from + " " + snippet)
	out := category
	for _, r := range rules {
		switch r.Match {
		case "sender":
			if addr != "" && addr == strings.ToLower(strings.TrimSpace(r.Value)) {
				out = r.Category
			}
		case "keyword":
			if v := strings.ToLower(strings.TrimSpace(r.Value)); v != "" && strings.Contains(text, v) {
				out = r.Category
			}
		}
	}
	return out
}

type mailRuleRequest struct {
	Match    string `json:"match"`
	Value    string `json:"value"`
	Category string `json:"category"`
}

func checkMailRule(q mailRuleRequest) (match, value, category string, err error) {
	match = strings.TrimSpace(q.Match)
	value = strings.TrimSpace(q.Value)
	category = strings.TrimSpace(q.Category)
	if (match != "sender" && match != "keyword") || value == "" || utf8.RuneCountInString(value) > 200 ||
		!mailCategories[category] || utf8.RuneCountInString(category) > 20 {
		return "", "", "", errInvalid
	}
	if match == "sender" {
		value = senderAddress(value)
		if value == "" || !strings.Contains(value, "@") {
			return "", "", "", errInvalid
		}
	}
	return match, value, category, nil
}

// mailRulesAPI serves GET/POST /v1/mail-rules and DELETE /v1/mail-rules/{id}.
func (s *server) mailRulesAPI(w http.ResponseWriter, r *http.Request) {
	owner, err := s.authorize(r)
	if err != nil {
		reply(w, status(err), nil)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	st, ok := s.store.(*store)
	if !ok {
		reply(w, 503, nil)
		return
	}
	id := r.PathValue("id")
	var data any
	switch {
	case r.Method == "GET" && id == "":
		data, err = st.mailRules(ctx, owner)
	case r.Method == "POST" && id == "":
		var q mailRuleRequest
		if !decodeBody(w, r, &q) {
			return
		}
		match, value, category, cerr := checkMailRule(q)
		if cerr != nil {
			err = cerr
			break
		}
		data, err = st.addMailRule(ctx, owner, match, value, category)
	case r.Method == "DELETE" && id != "":
		if !validID.MatchString(id) {
			err = errMissing
			break
		}
		err = st.removeMailRule(ctx, owner, id)
		if err == nil {
			w.WriteHeader(204)
			return
		}
	default:
		err = errInvalid
	}
	reply(w, status(err), data)
}

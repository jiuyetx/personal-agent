package webchat

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

type apnsClient struct {
	key                *ecdsa.PrivateKey
	team, keyID, topic string
	client             *http.Client
	mu                 sync.Mutex
	bearer             string
	issued             time.Time
}

var appleID = regexp.MustCompile(`^[A-Z0-9]{10}$`)
var appTopic = regexp.MustCompile(`^[a-zA-Z0-9.-]{3,120}$`)

func newAPNS() (*apnsClient, error) {
	team, id, topic, path := os.Getenv("WEBCHAT_APNS_TEAM_ID"), os.Getenv("WEBCHAT_APNS_KEY_ID"), os.Getenv("WEBCHAT_APNS_TOPIC"), os.Getenv("WEBCHAT_APNS_KEY_FILE")
	if team == "" && id == "" && topic == "" && path == "" {
		return nil, nil
	}
	if !appleID.MatchString(team) || !appleID.MatchString(id) || !appTopic.MatchString(topic) || path == "" {
		return nil, errors.New("incomplete APNs configuration")
	}
	data, err := os.ReadFile(path)
	if err != nil || len(data) > 8192 {
		return nil, errors.New("unable to read APNs signing key")
	}
	block, _ := pem.Decode(data)
	if block == nil {
		return nil, errors.New("invalid APNs signing key")
	}
	value, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	key, ok := value.(*ecdsa.PrivateKey)
	if err != nil || !ok || key.Curve != elliptic.P256() {
		return nil, errors.New("invalid APNs signing key")
	}
	p := &apnsClient{team: team, keyID: id, topic: topic, key: key, client: client(10 * time.Second)}
	p.client.Transport.(*http.Transport).ForceAttemptHTTP2 = true
	return p, nil
}

func (a *apnsClient) authToken(now time.Time) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.bearer != "" && now.Sub(a.issued) < 40*time.Minute {
		return a.bearer, nil
	}
	header, _ := json.Marshal(map[string]string{"alg": "ES256", "kid": a.keyID})
	claims, _ := json.Marshal(map[string]any{"iss": a.team, "iat": now.Unix()})
	body := base64.RawURLEncoding.EncodeToString(header) + "." + base64.RawURLEncoding.EncodeToString(claims)
	digest := sha256.Sum256([]byte(body))
	r, s, err := ecdsa.Sign(rand.Reader, a.key, digest[:])
	if err != nil {
		return "", err
	}
	var signature [64]byte
	r.FillBytes(signature[:32])
	s.FillBytes(signature[32:])
	a.bearer, a.issued = body+"."+base64.RawURLEncoding.EncodeToString(signature[:]), now
	return a.bearer, nil
}

type pushOutcome int

const (
	pushDelivered pushOutcome = iota
	pushRetry
	pushRemoveDevice
	pushRejected
)

func pushBody(outcome string) string {
	if outcome == "interest_brief" {
		return "个人兴趣简报已生成。"
	}
	switch outcome {
	case "completed", "executed":
		return "工作已完成，打开对话查看结果"
	case "failed", "expired", "uncertain":
		return "有一项工作需要你查看"
	default:
		return "对话有一条新进展"
	}
}

func (a *apnsClient) deliver(ctx context.Context, token, mode, event string, data agentEvent, now time.Time) pushOutcome {
	bearer, err := a.authToken(now)
	if err != nil {
		return pushRetry
	}
	host := "https://api.push.apple.com"
	if mode == "sandbox" {
		host = "https://api.sandbox.push.apple.com"
	}
	if !validID.MatchString(data.Target) || !validID.MatchString(event) {
		return pushRejected
	}
	// Only the destination ID is transmitted to Apple. No private excerpts.
	payload, _ := json.Marshal(map[string]any{
		"aps":       map[string]any{"alert": map[string]string{"title": "Personal Agent", "body": pushBody(data.Outcome)}, "sound": "default"},
		"pa_target": data.Target, "pa_kind": data.TargetKind, "pa_revision": data.Revision,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, host+"/3/device/"+token, bytes.NewReader(payload))
	if err != nil {
		return pushRejected
	}
	req.Header.Set("authorization", "bearer "+bearer)
	req.Header.Set("content-type", "application/json")
	req.Header.Set("apns-topic", a.topic)
	req.Header.Set("apns-push-type", "alert")
	req.Header.Set("apns-priority", "10")
	req.Header.Set("apns-expiration", fmt.Sprint(now.Add(time.Hour).Unix()))
	req.Header.Set("apns-collapse-id", event)
	resp, err := a.client.Do(req)
	if err != nil {
		return pushRetry
	}
	defer resp.Body.Close()
	if resp.StatusCode == 200 {
		return pushDelivered
	}
	var failure struct{ Reason string }
	_ = json.NewDecoder(io.LimitReader(resp.Body, 8192)).Decode(&failure)
	switch {
	case resp.StatusCode == 410 || (resp.StatusCode == 400 && failure.Reason == "BadDeviceToken"):
		return pushRemoveDevice
	case resp.StatusCode == 429 || resp.StatusCode >= 500:
		return pushRetry
	case resp.StatusCode == 403 && failure.Reason == "ExpiredProviderToken":
		a.mu.Lock()
		if a.bearer == bearer {
			a.bearer = ""
		}
		a.mu.Unlock()
		return pushRetry
	default:
		return pushRejected
	}
}

func apnsTokenOK(token string) bool {
	if len(token) < 16 || len(token) > 200 || token != strings.ToLower(token) {
		return false
	}
	_, err := hex.DecodeString(token)
	return err == nil
}

func deviceID(token, mode string) string { return eventID("apns", mode+"/"+token) }
func pushBinding(owner int64, id string) []byte {
	return fmt.Appendf(nil, "webchat/apns/v1/%d/%s", owner, id)
}

func (s *server) pushAPI(ctx context.Context, st *store, owner int64, r *http.Request) (any, error) {
	var err error
	if r.Method == http.MethodPost {
		var q struct {
			Token  string
			Mode   string
			Action string
		}
		if !decodeBody(r, &q) {
			return nil, errInvalid
		}
		if q.Action == "remove" && q.Token == "" && q.Mode == "" {
			err = st.scoped(ctx, owner, func(tx pgx.Tx) error {
				_, err := tx.Exec(ctx, "DELETE FROM webchat.push_devices WHERE owner_id=$1 AND session_digest=$2", owner, s.auth.requestDigest(r))
				return err
			})
			return map[string]bool{"available": s.apns != nil}, err
		}
		if !apnsTokenOK(q.Token) || (q.Mode != "sandbox" && q.Mode != "production") || (q.Action != "register" && q.Action != "remove") {
			return nil, errInvalid
		}
		id := deviceID(q.Token, q.Mode)
		err = st.scoped(ctx, owner, func(tx pgx.Tx) error {
			if q.Action == "remove" {
				_, err := tx.Exec(ctx, "DELETE FROM webchat.push_devices WHERE owner_id=$1 AND id=$2", owner, id)
				return err
			}
			if s.apns == nil {
				return errDenied
			}
			data := st.aead.Seal(nil, nil, []byte(q.Token), pushBinding(owner, id))
			_, err := tx.Exec(ctx, "SELECT webchat.register_push_device($1,$2,$3,$4)", id, s.auth.requestDigest(r), q.Mode, data)
			return err
		})
		if err != nil {
			return nil, err
		}
	}
	return map[string]bool{"available": s.apns != nil, "bark": owner > 0 && owner == st.barkOwner}, nil
}

type pushRef struct {
	owner         int64
	event, device string
}

func (s *server) pushTick(ctx context.Context, st *store) {
	query, cancel := context.WithTimeout(ctx, 4*time.Second)
	rows, err := st.db.Query(query, "SELECT owner_id,event_id,device_id FROM webchat.due_pushes()")
	var refs []pushRef
	if err == nil {
		for rows.Next() {
			var r pushRef
			if rows.Scan(&r.owner, &r.event, &r.device) == nil {
				refs = append(refs, r)
			}
		}
		rows.Close()
	}
	cancel()
	for _, r := range refs {
		if ctx.Err() != nil {
			return
		}
		s.sendPush(ctx, st, r, time.Now())
	}
}

func (s *server) sendPush(ctx context.Context, st *store, r pushRef, now time.Time) {
	lease := randomID()
	var payload, token []byte
	var mode string
	var deviceAt time.Time
	var count int
	var skip bool
	claim, cancel := context.WithTimeout(ctx, 5*time.Second)
	err := st.scoped(claim, r.owner, func(tx pgx.Tx) error {
		var expires time.Time
		var quietStart, quietEnd int
		err := tx.QueryRow(claim, `SELECT q.attempts,q.expires_at,e.payload,d.payload,d.mode,d.updated_at,
				coalesce(f.quiet_start,-1),coalesce(f.quiet_end,-1)
			FROM webchat.push_queue q JOIN webchat.agent_events e
			ON e.owner_id=q.owner_id AND e.id=q.event_id JOIN webchat.push_devices d
			ON d.owner_id=q.owner_id AND d.id=q.device_id
			LEFT JOIN webchat.followup_settings f ON f.owner_id=q.owner_id
			WHERE q.owner_id=$1 AND q.event_id=$2 AND q.device_id=$3 AND q.next_at<=$4
			FOR UPDATE OF q`, r.owner, r.event, r.device, now).Scan(&count, &expires, &payload, &token, &mode, &deviceAt, &quietStart, &quietEnd)
		if err != nil {
			return err
		}
		if expires.Before(now) || count >= 5 || deviceAt.Before(now.AddDate(0, 0, -30)) {
			skip = true
			_, err := tx.Exec(claim, "DELETE FROM webchat.push_queue WHERE owner_id=$1 AND event_id=$2 AND device_id=$3", r.owner, r.event, r.device)
			return err
		}
		until := quietUntil(now, quietStart, quietEnd)
		skip = until.After(now)
		if !skip {
			until = now.Add(2 * time.Minute)
		}
		_, err = tx.Exec(claim, "UPDATE webchat.push_queue SET lease=$4,next_at=$5 WHERE owner_id=$1 AND event_id=$2 AND device_id=$3",
			r.owner, r.event, r.device, lease, until)
		return err
	})
	cancel()
	if err != nil || skip {
		return
	}
	value, err := st.agentEventOpen(r.owner, r.event, payload)
	plain, tokenErr := st.aead.Open(nil, nil, token, pushBinding(r.owner, r.device))
	result := pushRejected
	if err == nil && tokenErr == nil && apnsTokenOK(string(plain)) {
		if value.Title != "" || value.Target == "" || value.TargetKind == "schedule" {
			value.Target, value.TargetKind = r.event, "followup"
		}
		if value.Outcome == "interest_brief" {
			result = pushRetry
			attempted := false
			guardErr := s.withInterestNotice(ctx, st, r.owner, value, func(send context.Context) {
				attempted = true
				result = s.apns.deliver(send, string(plain), mode, r.event, value, now)
			}, interestNoticeClaim{event: r.event, device: r.device, lease: lease})
			if errors.Is(guardErr, errDenied) || errors.Is(guardErr, pgx.ErrNoRows) {
				result = pushRejected
			} else if guardErr != nil && !(attempted && result == pushDelivered) {
				result = pushRetry
			}
		} else {
			result = s.apns.deliver(ctx, string(plain), mode, r.event, value, now)
		}
	}
	commit, finish := context.WithTimeout(context.WithoutCancel(ctx), 4*time.Second)
	defer finish()
	_ = st.scoped(commit, r.owner, func(tx pgx.Tx) error {
		if result == pushRetry {
			_, err := tx.Exec(commit, `UPDATE webchat.push_queue SET attempts=attempts+1,next_at=$5,lease=''
				WHERE owner_id=$1 AND event_id=$2 AND device_id=$3 AND lease=$4`,
				r.owner, r.event, r.device, lease, now.Add(time.Minute*time.Duration(1<<min(count, 4))))
			return err
		}
		tag, err := tx.Exec(commit, `DELETE FROM webchat.push_queue WHERE owner_id=$1 AND event_id=$2 AND device_id=$3 AND lease=$4`, r.owner, r.event, r.device, lease)
		if err == nil && tag.RowsAffected() == 1 && result == pushRemoveDevice {
			_, err = tx.Exec(commit, `DELETE FROM webchat.push_devices WHERE owner_id=$1 AND id=$2 AND updated_at=$3`, r.owner, r.device, deviceAt)
		}
		return err
	})
}

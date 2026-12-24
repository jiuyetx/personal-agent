// Package dataops checks source freshness and evaluates reconciled learning data.
package dataops

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"time"
)

const IndexMaxAge = 36 * time.Hour

type IndexWatermark struct {
	Refreshed time.Time `json:"refreshed_at"`
	SHA256    string    `json:"sha256"`
}

type IndexStatus struct {
	IndexWatermark
	Problem string
}

// InspectIndex compares the producer's refresh watermark and expected digest
// against the bytes available to the consumer. File mtime is not a watermark.
func InspectIndex(path string, now time.Time) IndexStatus {
	var out IndexStatus
	f, err := os.Open(path + ".watermark.json")
	if err != nil {
		out.Problem = "没有收到索引刷新水位"
		return out
	}
	err = json.NewDecoder(io.LimitReader(f, 4096)).Decode(&out.IndexWatermark)
	f.Close()
	digest, e := hex.DecodeString(out.SHA256)
	if err != nil || e != nil || len(digest) != sha256.Size || out.Refreshed.IsZero() || out.Refreshed.After(now.Add(time.Minute)) {
		out.Problem = "索引刷新水位无效"
		return out
	}
	data, err := os.Open(path)
	if err != nil {
		out.Problem = "索引文件未到达"
		return out
	}
	defer data.Close()
	h := sha256.New()
	if _, err = io.Copy(h, data); err != nil {
		out.Problem = "无法核对索引版本"
		return out
	}
	if fmt.Sprintf("%x", h.Sum(nil)) != out.SHA256 {
		out.Problem = "云端索引还未同步到刷新水位"
	} else if now.Sub(out.Refreshed) > IndexMaxAge {
		out.Problem = "知识库超过 36 小时未刷新"
	}
	return out
}

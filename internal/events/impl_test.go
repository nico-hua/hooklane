package events

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
)

// TestPrepareRequestHash 固定摘要格式，避免部署后已有幂等键因对象顺序、转义或数字精度变化而失效。
func TestPrepareRequestHash(t *testing.T) {
	const canonical = `{"a":[9007199254740993,1.0],"b":"你"}`
	digest := sha256.Sum256([]byte("order.paid\x00" + canonical))
	want := hex.EncodeToString(digest[:])
	for _, tc := range []struct {
		data string
		same bool
	}{
		{canonical, true},
		{`{ "b":"\u4f60", "a": [9007199254740993, 1.0] }`, true},
		{`{"a":[1.0,9007199254740993],"b":"你"}`, false},
		{`{"a":[9007199254740992,1.0],"b":"你"}`, false},
		{`{"a":[9007199254740993,1],"b":"你"}`, false},
	} {
		body := createInput{EventType: "　order.paid ", Data: jsontext.Value(tc.data)}
		row, err := prepare(pgtype.UUID{}, " key ", body)
		if err != nil {
			t.Fatal(err)
		}
		if row.IdempotencyKey != "key" || row.EventType != "order.paid" || (row.RequestHash == want) != tc.same {
			t.Errorf("规范化或摘要比较结果不符，输入为 %s", tc.data)
		}
		if tc.same && string(row.Data) != canonical {
			t.Errorf("规范化后的数据与摘要输入不一致，得到 %s", row.Data)
		}
	}
}

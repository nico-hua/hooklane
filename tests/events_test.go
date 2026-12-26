//go:build integration

package tests

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

const paidEvent = `{"event_type":"order.paid","data":{}}`

type eventSummary struct {
	ID           string    `json:"id"`
	ProjectID    string    `json:"project_id"`
	EventType    string    `json:"event_type"`
	MatchedCount int       `json:"matched_count"`
	CreatedAt    time.Time `json:"created_at"`
	RoutedAt     time.Time `json:"routed_at"`
}

type deliveryView struct {
	ID             string    `json:"id"`
	EventID        string    `json:"event_id"`
	EndpointID     string    `json:"endpoint_id"`
	EndpointName   string    `json:"endpoint_name"`
	SubscriptionID string    `json:"subscription_id"`
	TargetURL      string    `json:"target_url"`
	Status         string    `json:"status"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
}

// withIdempotencyKey 为本次测试复制的请求入口附加幂等键，复用常规及并发请求的生产路由。
func (f orgFixture) withIdempotencyKey(key string) orgFixture {
	router := f.router
	// 每个请求持有独立的请求头，原夹具和其他并发请求不受影响。
	f.router = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set("Idempotency-Key", key)
		router.ServeHTTP(w, r)
	})
	return f
}

// projectBase 拼接事件和投递查询共同使用的组织与项目路径。
func projectBase(org, project string) string {
	return orgPath + "/" + org + "/projects/" + project
}

// subscribedEndpoint 通过端点和订阅接口建立匹配条件，返回两个独立标识供投递断言使用。
func (f orgFixture) subscribedEndpoint(ctx context.Context, t *testing.T, base, token, endpoint, subscription string) (string, string) {
	t.Helper()
	id := createdID(t, f.call(ctx, "POST", base+"/endpoints", token, endpoint))
	sub := createdID(t, f.call(ctx, "POST", base+"/endpoints/"+id+"/subscription", token, subscription))
	return id, sub
}

// eventResponse 核对接入和重放仅公开摘要，并且响应前已完成路由。
func eventResponse(t *testing.T, rec *httptest.ResponseRecorder, status int) eventSummary {
	t.Helper()
	fields := orgJSON[map[string]json.RawMessage](t, rec, status)
	event := orgJSON[eventSummary](t, rec, status)
	if len(fields) != 6 || fields["matched_count"] == nil || event.ID == "" || event.ProjectID == "" ||
		event.EventType == "" || event.CreatedAt.IsZero() || event.RoutedAt.Before(event.CreatedAt) {
		t.Fatalf("事件摘要字段或路由时间不正确：%s", rec.Body)
	}
	return event
}

// eventRouting 核对精确和全量匹配、大小写、两个启停开关，以及配置变更后幂等重放保留的投递快照。
func (f orgFixture) eventRouting(t *testing.T) {
	ctx := t.Context()
	owner, org, project := f.endpointProject(ctx, t, "event-routing@example.com")
	base := projectBase(org, project)
	path := base + "/events"
	exact, exactSub := f.subscribedEndpoint(ctx, t, base, owner.token, newEndpoint, `{"event_types":["order.created","order.paid"]}`)
	all, allSub := f.subscribedEndpoint(ctx, t, base, owner.token, `{"name":"全量","target_url":"https://example.com/all"}`, allEvents)
	sender := f.withIdempotencyKey("order-1")
	const body = `{"event_type":"　order.paid ","data":{"order":{"id":9007199254740993,"amount":1}}}`
	event := eventResponse(t, sender.call(ctx, "POST", path, owner.token, body), 202)
	if event.ProjectID != project || event.EventType != "order.paid" || event.MatchedCount != 2 {
		t.Fatalf("应同时匹配精确订阅和全量订阅，实际为 %+v", event)
	}
	detail := path + "/" + event.ID
	read := f.call(ctx, "GET", detail, owner.token, "")
	fields := orgJSON[map[string]json.RawMessage](t, read, 200)
	got := orgJSON[struct {
		eventSummary
		Key  string                      `json:"idempotency_key"`
		Data map[string]map[string]int64 `json:"data"`
	}](t, read, 200)
	if len(fields) != 8 || got.eventSummary != event || got.Key != "order-1" ||
		got.Data["order"]["id"] != 9007199254740993 || got.Data["order"]["amount"] != 1 {
		t.Fatalf("事件详情字段或整数精度不正确：%s", read.Body)
	}
	deliveries := detail + "/deliveries"
	rows := orgJSON[[]deliveryView](t, f.call(ctx, "GET", deliveries, owner.token, ""), 200)
	want := map[string]struct{ sub, name, url string }{
		exact: {exactSub, "订单", endpointURL},
		all:   {allSub, "全量", "https://example.com/all"},
	}
	if len(rows) != len(want) {
		t.Fatalf("期望两个端点各一条投递，实际为 %+v", rows)
	}
	for i, row := range rows {
		target, ok := want[row.EndpointID]
		if !ok || row.ID == "" || row.EventID != event.ID || row.SubscriptionID != target.sub || row.EndpointName != target.name ||
			row.TargetURL != target.url || row.Status != "pending" || row.CreatedAt.IsZero() || row.UpdatedAt.Before(row.CreatedAt) {
			t.Fatalf("投递归属、目标或初始状态错误：%+v", row)
		}
		delete(want, row.EndpointID)
		page := fmt.Sprintf("%s?limit=1&offset=%d", deliveries, i)
		if list := orgJSON[[]deliveryView](t, f.call(ctx, "GET", page, owner.token, ""), 200); len(list) != 1 || list[0] != row {
			t.Fatalf("投递列表分页结果不一致：%+v", list)
		}
	}
	upper := eventResponse(t, f.withIdempotencyKey("case").call(ctx, "POST", path, owner.token, `{"event_type":"Order.paid","data":{}}`), 202)
	only := pageJSON[deliveryView](t, f.call(ctx, "GET", path+"/"+upper.ID+"/deliveries", owner.token, ""), 1)
	if upper.MatchedCount != 1 || len(only) != 1 || only[0].SubscriptionID != allSub {
		t.Fatalf("改变大小写后只应命中全量订阅，实际为 %+v", only)
	}

	expectOrgStatus(t, f.call(ctx, "PATCH", base+"/endpoints/"+exact, owner.token,
		`{"target_url":"https://example.com/changed","status":"disabled"}`), 200, "")
	expectOrgStatus(t, f.call(ctx, "PATCH", base+"/endpoints/"+all+"/subscription", owner.token, `{"status":"disabled"}`), 200, "")
	empty := eventResponse(t, f.withIdempotencyKey("none").call(ctx, "POST", path, owner.token, paidEvent), 202)
	none := pageJSON[deliveryView](t, f.call(ctx, "GET", path+"/"+empty.ID+"/deliveries", owner.token, ""), 0)
	if empty.MatchedCount != 0 || none == nil || len(none) != 0 {
		t.Fatalf("停用端点和停用订阅都不应命中，实际为 %+v，投递为 %#v", empty, none)
	}
	f.initialOutbox(ctx, t, empty)

	const reordered = `{"data": { "order": {"amount": 1, "id": 9007199254740993} }, "event_type":"order.paid"}`
	if replay := eventResponse(t, sender.call(ctx, "POST", path, owner.token, reordered), 200); replay != event {
		t.Fatalf("等价请求未复用原路由结果：%+v", replay)
	}
	for _, conflict := range []string{
		strings.Replace(body, "order.paid", "Order.paid", 1),
		strings.Replace(body, "9007199254740993", "9007199254740992", 1),
		strings.Replace(body, `"amount":1`, `"amount":1.0`, 1),
	} {
		expectOrgStatus(t, sender.call(ctx, "POST", path, owner.token, conflict), 409, "idempotency_conflict")
	}
	if after := orgJSON[[]deliveryView](t, f.call(ctx, "GET", deliveries, owner.token, ""), 200); !reflect.DeepEqual(after, rows) {
		t.Fatalf("配置变更或重复接入改变了历史投递：%+v", after)
	}
	for _, row := range rows {
		rec := f.call(ctx, "GET", base+"/deliveries/"+row.ID, owner.token, "")
		fields := orgJSON[map[string]json.RawMessage](t, rec, 200)
		if got := orgJSON[deliveryView](t, rec, 200); got != row || len(fields) != 13 ||
			string(fields["event_type"]) != `"order.paid"` || string(fields["generation"]) != "1" ||
			string(fields["retry_count"]) != "0" || string(fields["next_retry_at"]) != "null" {
			t.Fatalf("投递详情未保留原快照：%s", rec.Body)
		}
	}
}

// expectEventMetrics 通过生产路由匿名抓取指标，核对本次测试独立注册表里的两类接入计数。
func (f orgFixture) expectEventMetrics(t *testing.T, created, duplicates int) {
	t.Helper()
	rec := f.call(t.Context(), "GET", "/metrics", "", "")
	expectOrgStatus(t, rec, 200, "")
	for _, sample := range []string{
		fmt.Sprintf("hooklane_events_total %d", created),
		fmt.Sprintf("hooklane_event_duplicates_total %d", duplicates),
	} {
		if !strings.Contains(rec.Body.String(), "\n"+sample+"\n") {
			t.Errorf("接入指标未匹配 %s", sample)
		}
	}
}

// eventRollbackAndConcurrency 分别强制投递和 Outbox 写入失败，再并发重试同一幂等键，检查事务原子性和数据库约束。
func (f orgFixture) eventRollbackAndConcurrency(t *testing.T) {
	ctx := t.Context()
	f.router = newTestRouter(t, f.pool, f.key, f.secrets)
	owner, org, project := f.endpointProject(ctx, t, "event-rollback@example.com")
	base := projectBase(org, project)
	path := base + "/events"
	// 匹配查询按端点 ID 升序返回，指定第 501 个地址失败可覆盖首批 500 条已写入的路径。
	if _, err := f.pool.Exec(ctx, `WITH targets AS (
		INSERT INTO endpoints(id,project_id,name,target_url)
		SELECT ('00000000-0000-4000-a000-' || lpad(i::text,12,'0'))::uuid,$1,'端点' || i,'https://example.com/' || i
		FROM generate_series(1,501) i RETURNING id
	) INSERT INTO subscriptions(endpoint_id,event_types) SELECT id,ARRAY['*'] FROM targets`, project); err != nil {
		t.Fatal(err)
	}
	// 分别按项目和端点归属核对三张表，避免仅通过事件关联时遗漏残留的投递或任务。
	checkCounts := func(events, deliveries int) {
		t.Helper()
		var eventCount, deliveryCount, outboxCount int
		err := f.pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM events WHERE project_id=$1),
			(SELECT count(*) FROM event_deliveries d JOIN endpoints e ON e.id=d.endpoint_id WHERE e.project_id=$1),
			(SELECT count(*) FROM outbox_events o JOIN event_deliveries d ON d.id=o.delivery_id
			 JOIN endpoints e ON e.id=d.endpoint_id WHERE e.project_id=$1)`,
			project).Scan(&eventCount, &deliveryCount, &outboxCount)
		if err != nil || eventCount != events || deliveryCount != deliveries || outboxCount != deliveries {
			t.Fatalf("事件、投递、任务数量为 %d、%d、%d，期望 %d、%d、%d，错误为 %v",
				eventCount, deliveryCount, outboxCount, events, deliveries, deliveries, err)
		}
	}
	sender := f.withIdempotencyKey("race")
	if _, err := f.pool.Exec(ctx, `ALTER TABLE event_deliveries ADD CONSTRAINT fail_delivery
		CHECK (target_url <> 'https://example.com/501') NOT VALID`); err != nil {
		t.Fatal(err)
	}
	rec := sender.call(ctx, "POST", path, owner.token, paidEvent)
	if _, err := f.pool.Exec(ctx, "ALTER TABLE event_deliveries DROP CONSTRAINT fail_delivery"); err != nil {
		t.Fatal(err)
	}
	expectOrgStatus(t, rec, 500, "internal_error")
	checkCounts(0, 0)
	// 只限制新写入的首代任务，确认 Outbox 的 SQL 错误也会撤销已写入的全部投递。
	if _, err := f.pool.Exec(ctx, "ALTER TABLE outbox_events ADD CONSTRAINT fail_outbox CHECK (generation <> 1) NOT VALID"); err != nil {
		t.Fatal(err)
	}
	rec = sender.call(ctx, "POST", path, owner.token, paidEvent)
	if _, err := f.pool.Exec(ctx, "ALTER TABLE outbox_events DROP CONSTRAINT fail_outbox"); err != nil {
		t.Fatal(err)
	}
	expectOrgStatus(t, rec, 500, "internal_error")
	checkCounts(0, 0)
	sender.skipLastOutbox(ctx, t, path, owner.token)
	checkCounts(0, 0)
	f.expectEventMetrics(t, 0, 0)
	results := sender.competingPosts(ctx, [2]string{path, path}, owner.token, paidEvent)
	if results[1].Code == 202 {
		results[0], results[1] = results[1], results[0]
	}
	event := eventResponse(t, results[0], 202)
	replay := eventResponse(t, results[1], 200)
	if event != replay || event.MatchedCount != 501 {
		t.Fatalf("并发请求未共享同一份完整路由结果：%+v，%+v", event, replay)
	}
	checkCounts(1, 501)
	f.expectEventMetrics(t, 1, 1)
	f.initialOutbox(ctx, t, event)
	for _, page := range []struct {
		query string
		count int
	}{{"", 50}, {"?limit=100", 100}, {"?offset=500", 1}, {"?offset=501", 0}} {
		url := path + "/" + event.ID + "/deliveries" + page.query
		list := pageJSON[deliveryView](t, f.call(ctx, "GET", url, owner.token, ""), 501)
		if list == nil || len(list) != page.count {
			t.Fatalf("%s 期望 %d 条投递，实际为 %d 条", page.query, page.count, len(list))
		}
	}
	for _, tc := range []struct{ code, query string }{
		{"23505", `INSERT INTO events(project_id,event_type,data,idempotency_key,request_hash)
			SELECT project_id,event_type,data,idempotency_key,request_hash FROM events WHERE id=$1`},
		{"23505", `INSERT INTO event_deliveries(event_id,endpoint_id,subscription_id,target_url)
			SELECT event_id,endpoint_id,subscription_id,target_url FROM event_deliveries WHERE event_id=$1`},
		{"23514", `UPDATE events SET data='{"changed":true}' WHERE id=$1`},
		{"23514", `UPDATE events SET event_type='other' WHERE id=$1`},
		{"23514", `UPDATE event_deliveries SET status='invalid' WHERE event_id=$1`},
	} {
		_, err := f.pool.Exec(ctx, tc.query, event.ID)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != tc.code {
			t.Errorf("%s 期望 SQLSTATE %s，实际为 %v", tc.query, tc.code, err)
		}
	}
}

// eventInput 检查幂等键、事件类型、对象数据和整个请求体的字节边界，非法输入不得写入事件。
func (f orgFixture) eventInput(t *testing.T) {
	ctx := t.Context()
	owner, org, project := f.endpointProject(ctx, t, "event-input@example.com")
	path := projectBase(org, project) + "/events"
	expectOrgStatus(t, f.call(ctx, "POST", path, owner.token, paidEvent), 400, "invalid_input")
	for _, key := range []string{"", "  ", strings.Repeat("k", 256)} {
		expectOrgStatus(t, f.withIdempotencyKey(key).call(ctx, "POST", path, owner.token, paidEvent), 400, "invalid_input")
	}
	sender := f.withIdempotencyKey("x")
	longType := strings.Repeat("单", 100)
	for _, body := range []string{
		`{}`, `{"event_type":"x"}`, `{"data":{}}`, `{"event_type":"　 ","data":{}}`,
		`{"event_type":"*","data":{}}`, `{"event_type":"x.*","data":{}}`, `{"event_type":"` + longType + `单","data":{}}`,
		`{"event_type":"x","data":null}`, `{"event_type":"x","data":[]}`, `{"event_type":"x","data":42}`,
		`{"event_type":"x","data":{"invalid":"\u0000"}}`, `{"event_type":"x","data":{"outside_numeric":1e999999}}`,
		`{"event_type":"x","data":{"bad":"\ud800"}}`, `{"event_type":"\udfff","data":{}}`,
		`{"event_type":"x","data":{"a":1,"a":2}}`, `{"event_type":"x","event_type":"y","data":{}}`,
		`{"event_type":"x","data":"{}"}`, `{"event_type":"x","data":{},"project_id":"ignored"}`, paidEvent + "{}",
		`{"event_type":"x","data":{"value":"\u0000"}}`, `{"event_type":"x","data":{"value":1e200000}}`,
	} {
		rec := sender.call(ctx, "POST", path, owner.token, body)
		if rec.Code != 400 {
			t.Fatalf("非法请求 %s 返回 %d", body, rec.Code)
		}
		expectOrgStatus(t, rec, 400, "invalid_input")
	}
	body := `{"event_type":"　` + longType + ` ","data":{"valid":["\ufffd","\ud83d\ude80","\\ud800"]}}`
	body += strings.Repeat(" ", (1<<20)-len(body))
	expectOrgStatus(t, sender.call(ctx, "POST", path, owner.token, body+" "), 413, "payload_too_large")
	if list := orgJSON[[]eventSummary](t, f.call(ctx, "GET", path, owner.token, ""), 200); list == nil || len(list) != 0 {
		t.Fatalf("非法请求留下了事件：%#v", list)
	}
	maxKey := f.withIdempotencyKey(strings.Repeat("键", 255))
	if event := eventResponse(t, maxKey.call(ctx, "POST", path, owner.token, body), 202); event.EventType != longType {
		t.Fatalf("按字符计数的合法事件类型未保留：%+v", event)
	}
}

// eventScope 验证成员只读，项目间幂等键互不影响，且所有事件和投递接口均核对完整路径与身份。
func (f orgFixture) eventScope(t *testing.T) {
	ctx := t.Context()
	a, orgA, projectA := f.endpointProject(ctx, t, "event-a@example.com")
	b, orgB, projectB := f.endpointProject(ctx, t, "event-b@example.com")
	outsider := f.account(ctx, t, "event-outsider@example.com")
	// 操作者能同时访问两个组织，不能仅凭项目 ID 判断路径是否有效。
	if _, err := f.pool.Exec(ctx, `INSERT INTO organisation_members(organisation_id,user_id,role_type)
		VALUES ($1,$2,'member'),($3,$4,'member')`, orgA, b.id, orgB, a.id); err != nil {
		t.Fatal(err)
	}
	sibling := createdID(t, f.call(ctx, "POST", orgPath+"/"+orgA+"/projects", a.token, `{"name":"同组织另一个项目"}`))
	base := projectBase(orgA, projectA)
	other := projectBase(orgA, sibling)
	wrong := projectBase(orgB, projectA)
	path := base + "/events"
	f.subscribedEndpoint(ctx, t, base, a.token, newEndpoint, allEvents)
	sender := f.withIdempotencyKey("shared")
	expectOrgStatus(t, sender.call(ctx, "POST", path, "", paidEvent), 401, "invalid_token")
	expectOrgStatus(t, sender.call(ctx, "POST", path, b.token, paidEvent), 403, "forbidden")
	expectOrgStatus(t, sender.call(ctx, "POST", path, outsider.token, paidEvent), 404, "not_found")
	expectOrgStatus(t, sender.call(ctx, "POST", wrong+"/events", a.token, paidEvent), 404, "not_found")
	// 对无权写入的请求先返回权限结果，不读取或校验事件正文。
	expectOrgStatus(t, f.call(ctx, "POST", path, b.token, "{"), 403, "forbidden")
	expectOrgStatus(t, f.call(ctx, "POST", wrong+"/events", a.token, "{"), 404, "not_found")
	for _, id := range []string{orgA, projectA} {
		expectOrgStatus(t, sender.call(ctx, "POST", strings.Replace(path, id, "invalid", 1), a.token, paidEvent), 400, "invalid_input")
	}
	event := eventResponse(t, sender.call(ctx, "POST", path, a.token, paidEvent), 202)
	expectOrgStatus(t, sender.call(ctx, "POST", path, b.token, paidEvent), 403, "forbidden")
	second := eventResponse(t, sender.call(ctx, "POST", other+"/events", a.token, paidEvent), 202)
	if event.MatchedCount != 1 || second.MatchedCount != 0 || second.ID == event.ID || second.ProjectID != sibling {
		t.Fatalf("项目间的同键事件或订阅未隔离：%+v，%+v", event, second)
	}
	if rows := pageJSON[eventSummary](t, f.call(ctx, "GET", path, a.token, ""), 1); len(rows) != 1 || rows[0] != event {
		t.Fatalf("项目事件列表包含其他项目数据：%+v", rows)
	}
	detail := "/events/" + event.ID
	rows := orgJSON[[]deliveryView](t, f.call(ctx, "GET", base+detail+"/deliveries", a.token, ""), 200)
	if len(rows) != 1 {
		t.Fatalf("期望一条投递，实际为 %+v", rows)
	}
	delivery := "/deliveries/" + rows[0].ID
	for _, suffix := range []string{"/events", detail, detail + "/deliveries", "/deliveries", delivery, delivery + "/attempts"} {
		url := base + suffix
		owner := orgJSON[any](t, f.call(ctx, "GET", url, a.token, ""), 200)
		member := orgJSON[any](t, f.call(ctx, "GET", url, b.token, ""), 200)
		if !reflect.DeepEqual(owner, member) {
			t.Fatalf("成员与创建者读取 %s 的结果不一致", suffix)
		}
		expectOrgStatus(t, f.call(ctx, "GET", url, "", ""), 401, "invalid_token")
		expectOrgStatus(t, f.call(ctx, "GET", url, outsider.token, ""), 404, "not_found")
		expectOrgStatus(t, f.call(ctx, "GET", wrong+suffix, a.token, ""), 404, "not_found")
		for _, id := range []string{orgA, projectA, event.ID, rows[0].ID} {
			if strings.Contains(url, id) {
				expectOrgStatus(t, f.call(ctx, "GET", strings.Replace(url, id, "invalid", 1), a.token, ""), 400, "invalid_input")
			}
		}
		if suffix != "/events" && suffix != "/deliveries" {
			for _, mismatch := range []string{other, projectBase(orgB, projectB)} {
				expectOrgStatus(t, f.call(ctx, "GET", mismatch+suffix, a.token, ""), 404, "not_found")
			}
		}
	}
	replay := delivery + "/replay"
	const body = `{"generation":1}`
	expectOrgStatus(t, f.call(ctx, "POST", base+replay, "", body), 401, "invalid_token")
	expectOrgStatus(t, f.call(ctx, "POST", base+replay, b.token, body), 403, "forbidden")
	expectOrgStatus(t, f.call(ctx, "POST", base+replay, outsider.token, body), 404, "not_found")
	for _, mismatch := range []string{wrong, other, projectBase(orgB, projectB)} {
		expectOrgStatus(t, f.call(ctx, "POST", mismatch+replay, a.token, body), 404, "not_found")
	}
	for _, mismatch := range []string{other, projectBase(orgB, projectB)} {
		pageJSON[deliveryView](t, f.call(ctx, "GET", mismatch+"/deliveries", a.token, ""), 0)
	}
	for _, query := range []string{"?limit=0", "?limit=101", "?offset=-1", "?offset=abc", "?limit=1&limit=2"} {
		for _, list := range []string{path, base + detail + "/deliveries", base + "/deliveries", base + delivery + "/attempts"} {
			expectOrgStatus(t, f.call(ctx, "GET", list+query, a.token, ""), 400, "invalid_input")
		}
	}
}

// eventPagination 用交错时间与固定标识检查稳定排序、分页前的精确筛选和摘要字段范围。
func (f orgFixture) eventPagination(t *testing.T) {
	ctx := t.Context()
	owner, org, project := f.endpointProject(ctx, t, "event-pages@example.com")
	path := projectBase(org, project) + "/events"
	_, err := f.pool.Exec(ctx, `INSERT INTO events(id,project_id,event_type,data,idempotency_key,request_hash,created_at,routed_at)
		SELECT ('00000000-0000-4000-9000-' || lpad(i::text,12,'0'))::uuid,$1,
			CASE WHEN i%2=0 THEN 'order.paid' ELSE 'Order.paid' END,'{}',i::text,repeat('a',64),
			timestamptz '2026-01-01 00:00Z' + ((i+1)%2)*interval '1 hour',timestamptz '2026-01-01 02:00Z'
		FROM generate_series(1,101) i`, project)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, first := range []int{100, 101} {
		for i := first; i > 0; i -= 2 {
			ids = append(ids, fmt.Sprintf("00000000-0000-4000-9000-%012d", i))
		}
	}
	for _, page := range []struct {
		query string
		want  []string
		total int
	}{
		{"", ids[:50], 101}, {"?limit=100", ids[:100], 101}, {"?offset=49&limit=3", ids[49:52], 101},
		{"?offset=101", nil, 101}, {"?event_type=order.paid&limit=100", ids[:50], 50},
		{"?event_type=Order.paid&offset=1&limit=2", ids[51:53], 51}, {"?event_type=order", nil, 0},
		{"?event_type=order.paid&offset=51", nil, 50},
	} {
		rec := f.call(ctx, "GET", path+page.query, owner.token, "")
		rows := pageJSON[eventSummary](t, rec, page.total)
		fields := orgJSON[[]map[string]json.RawMessage](t, rec, 200)
		if rows == nil || len(rows) != len(page.want) {
			t.Fatalf("%s 应返回长度为 %d 的数组，实际为 %d 行", page.query, len(page.want), len(rows))
		}
		for i, row := range rows {
			if row.ID != page.want[i] || row.ProjectID != project || len(fields[i]) != 6 ||
				fields[i]["data"] != nil || fields[i]["idempotency_key"] != nil || fields[i]["request_hash"] != nil {
				t.Fatalf("%s 第 %d 行的事件归属、顺序或字段不正确：%+v", page.query, i+1, row)
			}
		}
	}
	for _, query := range []string{"?event_type=", "?event_type=*", "?event_type=a&event_type=b", "?event_type=" + strings.Repeat("x", 101)} {
		expectOrgStatus(t, f.call(ctx, "GET", path+query, owner.token, ""), 400, "invalid_input")
	}
}

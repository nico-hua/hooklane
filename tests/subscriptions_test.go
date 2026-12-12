//go:build integration

package tests

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/nico-hua/hooklane/internal/subscriptions/repo"
)

const allEvents = `{"event_types":["*"]}`

type subscriptionView struct {
	ID         string    `json:"id"`
	EndpointID string    `json:"endpoint_id"`
	EventTypes []string  `json:"event_types"`
	Status     string    `json:"status"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
}

// subscriptionLifecycle 验证并发创建只能成功一次，部分更新保留其余字段并覆盖整个事件数组。
func (f orgFixture) subscriptionLifecycle(t *testing.T) {
	ctx := t.Context()
	owner, org, project := f.endpointProject(ctx, t, "subscription-life@example.com")
	base := endpointPath(org, project)
	endpoint := createdID(t, f.call(ctx, "POST", base, owner.token, newEndpoint))
	path := base + "/" + endpoint + "/subscription"
	if got := orgJSON[*subscriptionView](t, f.call(ctx, "GET", path, owner.token, ""), 200); got != nil {
		t.Fatalf("未配置的端点应返回 null，实际为 %+v", got)
	}
	expectOrgStatus(t, f.call(ctx, "PATCH", path, owner.token, allEvents), 404, "not_found")
	body := `{"event_types":["　order.created ","order.paid","Order.paid"]}`
	results := f.competingPosts(ctx, [2]string{path, path}, owner.token, body)
	winner := oneWinner(t, results, 201, "subscription_exists")
	created := orgJSON[subscriptionView](t, results[winner], 201)
	if created.ID == "" || created.EndpointID != endpoint || created.Status != "active" ||
		created.CreatedAt.IsZero() || created.UpdatedAt.Before(created.CreatedAt) ||
		!slices.Equal(created.EventTypes, []string{"order.created", "order.paid", "Order.paid"}) {
		t.Fatalf("创建响应或事件类型规范化不正确：%+v", created)
	}
	expectOrgStatus(t, f.call(ctx, "POST", path, owner.token, allEvents), 409, "subscription_exists")
	var count int
	if err := f.pool.QueryRow(ctx, "SELECT count(*) FROM subscriptions WHERE endpoint_id=$1", endpoint).Scan(&count); err != nil || count != 1 {
		t.Fatalf("并发创建后预期一条订阅，实际为 %d，错误为 %v", count, err)
	}
	_, err := f.pool.Exec(ctx, "INSERT INTO subscriptions(endpoint_id, event_types) VALUES ($1, ARRAY['*'])", endpoint)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23505" || pgErr.ConstraintName != "subscriptions_endpoint_id_key" {
		t.Fatalf("数据库应拒绝同一端点重复订阅：%v", err)
	}
	if read := orgJSON[subscriptionView](t, f.call(ctx, "GET", path, owner.token, ""), 200); !reflect.DeepEqual(read, created) {
		t.Fatalf("重复创建改变了原订阅：%+v", read)
	}
	want := created
	for _, change := range []struct {
		body, status string
		events       []string
	}{
		{`{"status":"disabled"}`, "disabled", created.EventTypes},
		{`{"event_types":[" order.refunded "]}`, "disabled", []string{"order.refunded"}},
		{`{"status":"active","event_types":[" * "]}`, "active", []string{"*"}},
	} {
		got := orgJSON[subscriptionView](t, f.call(ctx, "PATCH", path, owner.token, change.body), 200)
		if !got.UpdatedAt.After(want.UpdatedAt) {
			t.Fatalf("修改订阅后更新时间未推进：%+v", got)
		}
		want.Status, want.EventTypes, want.UpdatedAt = change.status, change.events, got.UpdatedAt
		read := orgJSON[subscriptionView](t, f.call(ctx, "GET", path, owner.token, ""), 200)
		if !reflect.DeepEqual(got, want) || !reflect.DeepEqual(read, want) {
			t.Fatalf("部分更新 %s 返回 %+v，读回 %+v，期望 %+v", change.body, got, read, want)
		}
	}
}

// subscriptionInput 验证非法事件、只读字段、空更新，以及 PostgreSQL 自身的数组长度和状态约束。
func (f orgFixture) subscriptionInput(t *testing.T) {
	ctx := t.Context()
	owner, org, project := f.endpointProject(ctx, t, "subscription-input@example.com")
	base := endpointPath(org, project)
	id := createdID(t, f.call(ctx, "POST", base, owner.token, newEndpoint))
	path := base + "/" + id + "/subscription"
	for _, tc := range []struct {
		events []string
		status string
	}{{[]string{}, "active"}, {[]string{"order.created"}, "paused"}} {
		_, err := f.pool.Exec(ctx, "INSERT INTO subscriptions(endpoint_id,event_types,status) VALUES($1,$2,$3)", id, tc.events, tc.status)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "23514" {
			t.Fatalf("数据库应拒绝无效配置 %+v，实际错误为 %v", tc, err)
		}
	}
	for _, method := range []string{"POST", "PATCH"} {
		for _, body := range []string{
			`{}`, `{"event_types":null}`, `{"event_types":[]}`, `{"event_types":["a",null]}`,
			`{"event_types":[""]}`, `{"event_types":["　 "]}`, `{"event_types":["a"," a "]}`,
			`{"event_types":["order.*"]}`, `{"event_types":["*","x"]}`, `{"event_types":"x"}`,
			`{"event_types":["x"],"endpoint_id":"ignored"}`, `{"status":null}`, `{"status":"paused"}`,
		} {
			expectOrgStatus(t, f.call(ctx, method, path, owner.token, body), 400, "invalid_input")
		}
		if method == "POST" {
			expectOrgStatus(t, f.call(ctx, method, path, owner.token, `{"status":"active"}`), 400, "invalid_input")
			expectOrgStatus(t, f.call(ctx, method, path, owner.token, allEvents), 201, "")
		}
	}
	if got := orgJSON[subscriptionView](t, f.call(ctx, "GET", path, owner.token, ""), 200); got.Status != "active" || !slices.Equal(got.EventTypes, []string{"*"}) {
		t.Fatalf("非法修改改变了订阅：%+v", got)
	}
}

// subscriptionScope 验证成员只读、非成员不可见，以及组织、项目、端点任一层级错配时的拒绝行为。
func (f orgFixture) subscriptionScope(t *testing.T) {
	ctx := t.Context()
	a, orgA, projectA := f.endpointProject(ctx, t, "subscription-a@example.com")
	b, orgB, projectB := f.endpointProject(ctx, t, "subscription-b@example.com")
	outsider := f.account(ctx, t, "subscription-outsider@example.com")
	// 让两个创建者互为对方组织的成员，保证仅验证可见性无法通过归属检查。
	if _, err := f.pool.Exec(ctx, `INSERT INTO organisation_members(organisation_id,user_id,role_type)
		VALUES ($1,$2,'member'),($3,$4,'member')`, orgA, b.id, orgB, a.id); err != nil {
		t.Fatal(err)
	}
	base := endpointPath(orgA, projectA)
	endpoint := createdID(t, f.call(ctx, "POST", base, a.token, newEndpoint))
	sibling := createdID(t, f.call(ctx, "POST", orgPath+"/"+orgA+"/projects", a.token, `{"name":"同组织另一个项目"}`))
	suffix := "/" + endpoint + "/subscription"
	path := base + suffix
	expectOrgStatus(t, f.call(ctx, "POST", path, b.token, allEvents), 403, "forbidden")
	created := orgJSON[subscriptionView](t, f.call(ctx, "POST", path, a.token, allEvents), 201)
	expectOrgStatus(t, f.call(ctx, "PATCH", path, b.token, `{"status":"disabled"}`), 403, "forbidden")
	for _, request := range []struct{ method, body string }{
		{"GET", ""}, {"POST", allEvents}, {"PATCH", `{"status":"disabled"}`},
	} {
		expectOrgStatus(t, f.call(ctx, request.method, path, "", request.body), 401, "invalid_token")
		expectOrgStatus(t, f.call(ctx, request.method, path, outsider.token, request.body), 404, "not_found")
		for _, id := range []string{orgA, projectA, endpoint} {
			invalid := strings.Replace(path, id, "not-a-uuid", 1)
			expectOrgStatus(t, f.call(ctx, request.method, invalid, a.token, request.body), 400, "invalid_input")
		}
		for _, wrong := range []string{
			endpointPath(orgB, projectA) + suffix,
			endpointPath(orgB, projectB) + suffix,
			endpointPath(orgA, sibling) + suffix,
			base + "/00000000-0000-0000-0000-000000000001/subscription",
		} {
			expectOrgStatus(t, f.call(ctx, request.method, wrong, a.token, request.body), 404, "not_found")
		}
	}
	read := orgJSON[subscriptionView](t, f.call(ctx, "GET", path, b.token, ""), 200)
	if !reflect.DeepEqual(read, created) {
		t.Fatalf("成员读回的订阅与原始记录不符：%+v", read)
	}
}

// subscriptionMatches 直接调用 sqlc 查询，检验项目隔离、事件大小写、全量匹配以及两个独立开关。
func (f orgFixture) subscriptionMatches(t *testing.T) {
	ctx := t.Context()
	owner, org, project := f.endpointProject(ctx, t, "subscription-match@example.com")
	base := endpointPath(org, project)
	exactID := createdID(t, f.call(ctx, "POST", base, owner.token, newEndpoint))
	allID := createdID(t, f.call(ctx, "POST", base, owner.token, `{"name":"全量","target_url":"https://example.com/all"}`))
	exactPath := base + "/" + exactID + "/subscription"
	allPath := base + "/" + allID + "/subscription"
	exact := createdID(t, f.call(ctx, "POST", exactPath, owner.token, `{"event_types":["order.created","order.paid"]}`))
	all := createdID(t, f.call(ctx, "POST", allPath, owner.token, allEvents))
	sibling := createdID(t, f.call(ctx, "POST", orgPath+"/"+org+"/projects", owner.token, `{"name":"另一项目"}`))
	q := repo.New(f.pool)
	// 按订阅 ID 核对端点 ID，同时检查结果条数，避免顺序或重复结果影响断言。
	check := func(projectID, event string, want map[string]string) {
		t.Helper()
		var id pgtype.UUID
		if err := id.Scan(projectID); err != nil {
			t.Fatal(err)
		}
		rows, err := q.MatchSubscriptions(ctx, repo.MatchSubscriptionsParams{ProjectID: id, EventType: event})
		if err != nil {
			t.Fatal(err)
		}
		got := make(map[string]string)
		for _, row := range rows {
			got[row.SubscriptionID.String()] = row.EndpointID.String()
		}
		if len(rows) != len(want) || !reflect.DeepEqual(got, want) {
			t.Fatalf("项目 %s 事件 %q 命中 %+v，期望 %+v", projectID, event, rows, want)
		}
	}
	both := map[string]string{exact: exactID, all: allID}
	wildcard := map[string]string{all: allID}
	none := map[string]string{}
	check(project, "order.created", both)
	check(project, "order.paid", both)
	check(project, "Order.paid", wildcard)
	check(project, "order", wildcard)
	check(sibling, "order.paid", none)
	expectOrgStatus(t, f.call(ctx, "PATCH", allPath, owner.token, `{"status":"disabled"}`), 200, "")
	check(project, "order.refunded", none)
	check(project, "order.paid", map[string]string{exact: exactID})
	expectOrgStatus(t, f.call(ctx, "PATCH", base+"/"+exactID, owner.token, `{"status":"disabled"}`), 200, "")
	check(project, "order.paid", none)
	if sub := orgJSON[subscriptionView](t, f.call(ctx, "GET", exactPath, owner.token, ""), 200); sub.Status != "active" {
		t.Fatal("停用端点改变了订阅状态")
	}
	if ep := orgJSON[endpointView](t, f.call(ctx, "GET", base+"/"+allID, owner.token, ""), 200); ep.Status != "active" {
		t.Fatal("停用订阅改变了端点状态")
	}
	expectOrgStatus(t, f.call(ctx, "PATCH", allPath, owner.token, `{"status":"active"}`), 200, "")
	check(project, "order.paid", wildcard)
	expectOrgStatus(t, f.call(ctx, "PATCH", base+"/"+exactID, owner.token, `{"status":"active"}`), 200, "")
	check(project, "order.paid", both)
}

//go:build integration

package tests

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
)

type projectView struct {
	ID             string    `json:"id"`
	OrganisationID string    `json:"organisation_id"`
	Name           string    `json:"name"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
}

// projectResponse 校验详情和写入接口公开的五个字段及其时间格式，并返回可与数据库核对的内容。
func projectResponse(t *testing.T, rec *httptest.ResponseRecorder, status int) projectView {
	t.Helper()
	fields := orgJSON[map[string]json.RawMessage](t, rec, status)
	if len(fields) != 5 {
		t.Fatalf("项目响应应包含五个字段，实际为 %s", rec.Body)
	}
	var p projectView
	var id, org pgtype.UUID
	err := json.Unmarshal(rec.Body.Bytes(), &p)
	if err != nil || id.Scan(p.ID) != nil || org.Scan(p.OrganisationID) != nil ||
		p.Name == "" || p.CreatedAt.IsZero() || p.UpdatedAt.Before(p.CreatedAt) {
		t.Fatalf("项目字段不完整或类型错误：%s", rec.Body)
	}
	return p
}

// projectLifecycle 验证并发创建、两种重名冲突、Unicode 名称边界和改名后公开时间。
func (f orgFixture) projectLifecycle(t *testing.T) {
	ctx := t.Context()
	owner := f.account(ctx, t, "project-life@example.com")
	org := createdID(t, f.call(ctx, "POST", orgPath, owner.token, `{"name":"项目生命周期"}`))
	path := orgPath + "/" + org + "/projects"
	if list := pageJSON[projectView](t, f.call(ctx, "GET", path, owner.token, ""), 0); list == nil || len(list) != 0 {
		t.Fatalf("新组织应返回空项目数组，实际为 %#v", list)
	}

	longName := strings.Repeat("项", 100)
	body := `{"name":"　` + longName + `  "}`
	requests := f.competingPosts(ctx, [2]string{path, path}, owner.token, body)
	p := projectResponse(t, requests[oneWinner(t, requests, 201, "project_name_taken")], 201)
	if p.OrganisationID != org || p.Name != longName {
		t.Fatalf("创建后的项目归属或名称有误：%+v", p)
	}
	detail := path + "/" + p.ID
	if list := orgJSON[[]projectView](t, f.call(ctx, "GET", path, owner.token, ""), 200); len(list) != 1 || list[0] != p {
		t.Fatalf("并发创建后应仅有一个项目，实际为 %+v", list)
	}
	for _, bad := range []string{`{"name":"　 "}`, `{"name":"` + longName + `项"}`, `{"name":"合法","owner_id":"other"}`, `{}`} {
		expectOrgStatus(t, f.call(ctx, "POST", path, owner.token, bad), 400, "invalid_input")
		expectOrgStatus(t, f.call(ctx, "PATCH", detail, owner.token, bad), 400, "invalid_input")
	}
	other := projectResponse(t, f.call(ctx, "POST", path, owner.token, `{"name":"乙"}`), 201)
	expectOrgStatus(t, f.call(ctx, "PATCH", detail, owner.token, `{"name":" 乙 "}`), 409, "project_name_taken")
	if got := projectResponse(t, f.call(ctx, "GET", detail, owner.token, ""), 200); got != p {
		t.Fatalf("被拒绝的改名改变了项目：%+v", got)
	}
	for _, name := range []string{"改", "改"} {
		got := projectResponse(t, f.call(ctx, "PATCH", detail, owner.token, `{"name":"　`+name+`  "}`), 200)
		if got.Name != name || got.ID != p.ID || got.OrganisationID != org || !got.CreatedAt.Equal(p.CreatedAt) || !got.UpdatedAt.After(p.UpdatedAt) {
			t.Fatalf("改名未按约定保留标识和创建时间并更新修改时间：改名前 %+v，改名后 %+v", p, got)
		}
		p = got
	}
	var stored projectView
	err := f.pool.QueryRow(ctx, "SELECT id::text, organisation_id::text, name, created_at, updated_at FROM projects WHERE id=$1", p.ID).
		Scan(&stored.ID, &stored.OrganisationID, &stored.Name, &stored.CreatedAt, &stored.UpdatedAt)
	if err != nil || stored.ID != p.ID || stored.OrganisationID != p.OrganisationID || stored.Name != p.Name ||
		!stored.CreatedAt.Equal(p.CreatedAt) || !stored.UpdatedAt.Equal(p.UpdatedAt) {
		t.Fatalf("最终响应与数据库记录不一致：%+v，错误为 %v", stored, err)
	}
	if got := projectResponse(t, f.call(ctx, "GET", path+"/"+other.ID, owner.token, ""), 200); got != other {
		t.Fatalf("修改了其他项目：%+v", got)
	}
	for _, name := range []string{"Pay", "pay"} {
		got := projectResponse(t, f.call(ctx, "POST", path, owner.token, `{"name":"`+name+`"}`), 201)
		if got.Name != name {
			t.Fatalf("项目名 %q 应保留大小写，实际为 %q", name, got.Name)
		}
	}
	for _, invalidName := range []string{"", longName + "项"} {
		_, err := f.pool.Exec(ctx, "INSERT INTO projects(organisation_id, name) VALUES ($1,$2)", org, invalidName)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "23514" {
			t.Fatalf("数据库应以检查约束拒绝名称 %q，实际为 %v", invalidName, err)
		}
	}
}

// projectScope 验证两个组织可使用同名项目，且同时属于两个组织的用户也不能混用组织和项目 ID。
func (f orgFixture) projectScope(t *testing.T) {
	ctx := t.Context()
	alice := f.account(ctx, t, "project-a@example.com")
	bob := f.account(ctx, t, "project-b@example.com")
	outsider := f.account(ctx, t, "project-outsider@example.com")
	a := createdID(t, f.call(ctx, "POST", orgPath, alice.token, `{"name":"项目组织 A"}`))
	b := createdID(t, f.call(ctx, "POST", orgPath, bob.token, `{"name":"项目组织 B"}`))
	_, err := f.pool.Exec(ctx, `INSERT INTO organisation_members(organisation_id,user_id,role_type)
		VALUES($1,$2,'member'),($3,$4,'member')`, a, bob.id, b, alice.id)
	if err != nil {
		t.Fatal(err)
	}
	pathA := orgPath + "/" + a + "/projects"
	pathB := orgPath + "/" + b + "/projects"
	const body = `{"name":"共享名称"}`
	projectA := projectResponse(t, f.call(ctx, "POST", pathA, alice.token, body), 201)
	projectB := projectResponse(t, f.call(ctx, "POST", pathB, bob.token, body), 201)
	if projectA.Name != projectB.Name || projectA.ID == projectB.ID || projectA.OrganisationID != a || projectB.OrganisationID != b {
		t.Fatalf("两个组织的同名项目未正确隔离：%+v，%+v", projectA, projectB)
	}
	detailA := pathA + "/" + projectA.ID
	detailB := pathB + "/" + projectB.ID
	const rename = `{"name":"新名"}`
	for _, account := range []orgAccount{alice, bob} {
		list := pageJSON[projectView](t, f.call(ctx, "GET", pathA, account.token, ""), 1)
		got := projectResponse(t, f.call(ctx, "GET", detailA, account.token, ""), 200)
		if len(list) != 1 || list[0] != projectA || got != projectA {
			t.Fatalf("成员读取项目列表或详情不正确：%+v，%+v", list, got)
		}
	}
	expectOrgStatus(t, f.call(ctx, "POST", pathA, bob.token, rename), 403, "forbidden")
	expectOrgStatus(t, f.call(ctx, "PATCH", detailA, bob.token, rename), 403, "forbidden")
	for _, tc := range []struct{ method, path, body string }{
		{"GET", pathA, ""}, {"POST", pathA, rename}, {"GET", detailA, ""}, {"PATCH", detailA, rename},
	} {
		expectOrgStatus(t, f.call(ctx, tc.method, tc.path, outsider.token, tc.body), 404, "not_found")
	}
	for _, account := range []orgAccount{alice, bob} {
		expectOrgStatus(t, f.call(ctx, "GET", pathA+"/"+projectB.ID, account.token, ""), 404, "not_found")
		expectOrgStatus(t, f.call(ctx, "PATCH", pathA+"/"+projectB.ID, account.token, rename), 404, "not_found")
	}
	if got := projectResponse(t, f.call(ctx, "GET", detailB, bob.token, ""), 200); got != projectB {
		t.Fatalf("跨组织请求改变了 B 的项目：%+v", got)
	}
	const badOrg = orgPath + "/wrong-id/projects"
	for _, tc := range []struct{ method, path, body string }{
		{"GET", badOrg, ""}, {"POST", badOrg, rename}, {"GET", badOrg + "/" + projectA.ID, ""},
		{"PATCH", badOrg + "/" + projectA.ID, rename}, {"GET", pathA + "/wrong-id", ""},
		{"PATCH", pathA + "/wrong-id", rename},
	} {
		expectOrgStatus(t, f.call(ctx, tc.method, tc.path, alice.token, tc.body), 400, "invalid_input")
	}
}

// projectPagination 使用固定 UUID 和交错创建时间，验证各页按创建时间及 ID 同时降序排列。
func (f orgFixture) projectPagination(t *testing.T) {
	ctx := t.Context()
	owner := f.account(ctx, t, "project-pages@example.com")
	org := createdID(t, f.call(ctx, "POST", orgPath, owner.token, `{"name":"项目分页"}`))
	path := orgPath + "/" + org + "/projects"
	_, err := f.pool.Exec(ctx, `INSERT INTO projects(id, organisation_id, name, created_at)
		SELECT ('00000000-0000-4000-8000-' || lpad(i::text,12,'0'))::uuid, $1, '项目' || i::text,
			timestamptz '2026-01-01 00:00Z' + ((i+1)%2)*interval '1 hour'
		FROM generate_series(1,103) i`, org)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	// 偶数编号的创建时间较晚；每组内 UUID 与编号同序。
	for _, first := range []int{102, 103} {
		for i := first; i > 0; i -= 2 {
			names = append(names, fmt.Sprintf("项目%d", i))
		}
	}
	for _, page := range []struct {
		query      string
		start, end int
	}{
		{"", 0, 50}, {"?limit=100", 0, 100}, {"?limit=4&offset=49", 49, 53},
		{"?offset=100", 100, 103}, {"?limit=1&offset=103", 103, 103},
	} {
		rows := pageJSON[projectView](t, f.call(ctx, "GET", path+page.query, owner.token, ""), len(names))
		want := names[page.start:page.end]
		if rows == nil || len(rows) != len(want) {
			t.Fatalf("%s 返回 %d 行，期望长度为 %d 的数组", page.query, len(rows), len(want))
		}
		for i, row := range rows {
			if row.Name != want[i] || row.OrganisationID != org {
				t.Fatalf("%s 中第 %d 个项目为 %+v，期望 %s", page.query, i+1, row, want[i])
			}
		}
	}
	for _, query := range []string{"?limit=0", "?limit=101", "?limit=abc", "?offset=-1", "?offset=1.5"} {
		expectOrgStatus(t, f.call(ctx, "GET", path+query, owner.token, ""), 400, "invalid_input")
	}
}

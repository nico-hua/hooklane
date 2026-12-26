//go:build integration

package tests

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/hibiken/asynq"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/nico-hua/hooklane/internal/outbox/repo"
	"github.com/nico-hua/hooklane/internal/queue"
)

// TestRelayFairness 在同一 Relay 多次领取时核对单组织吞吐、新加入组织的机会及跨批次游标。
func TestRelayFairness(t *testing.T) {
	c := newConsumerFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	project := projectResponse(t, c.call(ctx, "GET", c.base, c.owner.token, ""), 200)
	org := project.OrganisationID

	// 大组织原有一个端点，再匹配三百个端点，让小组织排在按时间取出的候选集之外。
	if _, err := c.pool.Exec(ctx, `WITH targets AS (
		INSERT INTO endpoints(project_id,name,target_url)
		SELECT $1,'积压端点' || i,'https://example.com/' || i FROM generate_series(1,300) i RETURNING id
	) INSERT INTO subscriptions(endpoint_id,event_types) SELECT id,ARRAY['*'] FROM targets`, project.ID); err != nil {
		t.Fatal(err)
	}
	// 同一事件全部任务的到期时间相同，按 UUID 升序核对组织内部顺序。
	create := func(base, token, key string) []string {
		t.Helper()
		event := eventResponse(t, c.withIdempotencyKey(key).call(ctx, "POST", base+"/events", token, paidEvent), 202)
		return c.initialOutbox(ctx, t, event)
	}
	backlog := create(c.base, c.owner.token, "backlog")
	if len(backlog) != 301 {
		t.Fatalf("大组织应有 301 条积压任务，实际 %d", len(backlog))
	}
	// 夹具的发布并发和批次上限均为三。并发入队完成顺序不固定，逐批核对任务集合。
	pending := 0
	publish := func(want ...string) {
		t.Helper()
		if n, err := c.relay.RunOnce(ctx); err != nil || n != len(want) {
			t.Fatalf("预期领取 %d 条，实际 %d，错误 %v", len(want), n, err)
		}
		pending += len(want)
		info, err := c.inspector.GetQueueInfo(queue.QueueName)
		if err != nil || info.Pending != pending {
			t.Fatalf("应有 %d 条待消费任务，实际 %v，错误 %v", pending, info, err)
		}
		for _, id := range want {
			task, err := c.inspector.GetTaskInfo(queue.QueueName, id)
			if err != nil || task.State != asynq.TaskStatePending {
				t.Fatalf("第 %d 批未按轮次发布任务 %s，错误 %v", pending/3, id, err)
			}
		}
	}
	publish(backlog[:3]...)
	small := c
	owner, smallOrg, smallProject := c.endpointProject(ctx, t, "late@example.com")
	small.owner, small.base = owner, projectBase(smallOrg, smallProject)
	c.subscribedEndpoint(ctx, t, small.base, owner.token, newEndpoint, allEvents)
	late := small.createTask(ctx, t, "late")
	publish(late, backlog[3], backlog[4])

	// 大组织另一个项目的一条 ready 任务，在本组织过期租约之后、原有积压之前到期。
	sibling := c
	id := createdID(t, c.call(ctx, "POST", orgPath+"/"+org+"/projects", c.owner.token, `{"name":"第二项目"}`))
	sibling.base = projectBase(org, id)
	c.subscribedEndpoint(ctx, t, sibling.base, c.owner.token, newEndpoint, allEvents)
	ready := sibling.createTask(ctx, t, "sibling")
	expired := backlog[len(backlog)-1]
	if _, err := c.pool.Exec(ctx, `UPDATE outbox_events SET available_at=now()-interval '1 hour' WHERE id=$1`, ready); err != nil {
		t.Fatal(err)
	}
	if _, err := c.pool.Exec(ctx, `UPDATE outbox_events SET status='leased', lock_token=gen_random_uuid(),
		locked_until=now()-interval '2 hours', publish_attempts=1 WHERE id=$1`, expired); err != nil {
		t.Fatal(err)
	}
	byOrg := map[string][]string{org: {expired, ready, backlog[5]}}
	active := []string{org}
	for i := range 4 {
		member, organisation, projectID := c.endpointProject(ctx, t, fmt.Sprintf("rr%d@example.com", i))
		base := projectBase(organisation, projectID)
		for j := range 3 {
			target := fmt.Sprintf(`{"name":"回调%d","target_url":"https://example.com/%d"}`, j, j)
			c.subscribedEndpoint(ctx, t, base, member.token, target, allEvents)
		}
		byOrg[organisation] = create(base, member.token, "rounds")
		active = append(active, organisation)
	}
	slices.Sort(active)
	c.checkRoundOrder(ctx, t, active, byOrg, backlog[6:9])

	// 上批最后领取的是大组织。五个组织按 UUID 环状前进，五批共十五条，每个组织恰好三次。
	start := slices.Index(active, org) + 1
	var roundRobin []string
	for round := range 3 {
		for i := range active {
			group := active[(start+i)%len(active)]
			roundRobin = append(roundRobin, byOrg[group][round])
		}
	}
	for batch := range slices.Chunk(roundRobin, 3) {
		publish(batch...)
	}
}

// checkRoundOrder 直接检查领取语句的返回次序，并回滚所有变更，供真实 Relay 使用同一批任务。
func (c consumerFixture) checkRoundOrder(ctx context.Context, t *testing.T, active []string, byOrg map[string][]string, unlocked []string) {
	t.Helper()
	tx, err := c.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	params := repo.ClaimOutboxEventsParams{
		BatchSize: int32(3 * len(active)), LeaseDuration: pgtype.Interval{Microseconds: time.Minute.Microseconds(), Valid: true},
	}
	rows, err := repo.New(tx).ClaimOutboxEvents(ctx, params)
	if err != nil || len(rows) != int(params.BatchSize) {
		t.Fatalf("预期每个组织领取三条，实际 %d，错误 %v", len(rows), err)
	}
	for i, row := range rows {
		group := active[i%len(active)]
		expected := byOrg[group][i/len(active)]
		if row.OrganisationID.String() != group || row.ID.String() != expected {
			t.Fatalf("第 %d 条预期组织 %s、任务 %s，实际为 %s、%s", i+1, group, expected, row.OrganisationID, row.ID)
		}
	}

	// 第一个事务仍持有这十五条的行锁。另一个连接应能跳过它们，并从大组织继续取满一批。
	other, err := c.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Rollback(ctx)
	params.BatchSize = int32(len(unlocked))
	more, err := repo.New(other).ClaimOutboxEvents(ctx, params)
	if err != nil || len(more) != len(unlocked) {
		t.Fatalf("跳过已锁任务后应补足三条，实际 %d，错误 %v", len(more), err)
	}
	for i, row := range more {
		if row.ID.String() != unlocked[i] {
			t.Fatalf("跳过已锁行后应领取 %s，实际为 %s", unlocked[i], row.ID)
		}
	}
}

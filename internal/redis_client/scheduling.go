package redis_client

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/go-redis/redis/v8"
	"github.com/russellb/canhazgpu/internal/types"
	"os"
	"time"
)

const AgingKey = types.RedisKeyPrefix + "short_priority_aging"
const eventsKey = types.RedisKeyPrefix + "task_events"

// A missing key keeps FIFO. All clients read the same host policy at admission.
func (c *Client) QueueAging(ctx context.Context) (time.Duration, error) {
	v, err := c.rdb.Get(ctx, AgingKey).Result()
	if err == redis.Nil {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	d, err := time.ParseDuration(v)
	if err != nil || d <= 0 {
		return 0, nil
	}
	return d, nil
}

type TaskEvent struct {
	At    time.Time `json:"at"`
	Kind  string    `json:"event"`
	ID    string    `json:"task_id"`
	User  string    `json:"user"`
	Limit int64     `json:"runtime_seconds"`
	GPUs  []int     `json:"gpus,omitempty"`
	Count int       `json:"requested_count,omitempty"`
	Type  string    `json:"reservation_type,omitempty"`
	PID   int       `json:"pid,omitempty"`
}

// Best effort. Never include command lines or environment variables.
func (c *Client) Trace(ctx context.Context, e TaskEvent) {
	if e.ID == "" {
		return
	}
	e.At = time.Now().UTC()
	data, _ := json.Marshal(e)
	pipe := c.rdb.TxPipeline()
	pipe.ZAdd(ctx, eventsKey, &redis.Z{Score: float64(e.At.UnixMicro()), Member: string(data)})
	pipe.ZRemRangeByScore(ctx, eventsKey, "-inf", fmt.Sprint(e.At.Add(-90*24*time.Hour).UnixMicro()))
	pipe.Expire(ctx, eventsKey, 90*24*time.Hour)
	if _, err := pipe.Exec(ctx); err != nil {
		fmt.Fprintln(os.Stderr, "CHG trace:", err)
	}
}

func (c *Client) Events(ctx context.Context) ([]string, error) {
	return c.rdb.ZRange(ctx, eventsKey, 0, -1).Result()
}

// Only emit a release after the matching reservation has been cleared.
func (c *Client) ReleaseState(ctx context.Context, id int, old, next *types.GPUState) error {
	if old == nil {
		return fmt.Errorf("missing reservation")
	}
	key := fmt.Sprintf("%sgpu:%d", types.RedisKeyPrefix, id)
	data, err := json.Marshal(next)
	if err != nil {
		return err
	}
	n, err := c.rdb.Eval(ctx, `
 local raw=redis.call("GET",KEYS[1])
 if not raw then return 0 end
 local state=cjson.decode(raw)
 if (state.task_id or "")~=ARGV[1] or state.user~=ARGV[2] then return 0 end
 redis.call("SET",KEYS[1],ARGV[3])
 return 1`, []string{key}, old.TaskID, old.User, string(data)).Int()
	if err != nil {
		return err
	}
	if n != 1 {
		return fmt.Errorf("reservation changed")
	}
	c.Trace(ctx, TaskEvent{Kind: "release", ID: old.TaskID, User: old.ActualUser, Limit: old.RuntimeSeconds, GPUs: []int{id}})
	return nil
}

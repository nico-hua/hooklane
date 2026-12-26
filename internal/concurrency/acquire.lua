-- 两个有序集合分别记录组织、端点的在途投递。分值是 Redis 时钟下的过期毫秒数。
local clock = redis.call('TIME')
local now = clock[1] * 1000 + math.floor(clock[2] / 1000)
local expires = now + tonumber(ARGV[2])

-- 先清理两级到期许可。任一级已满都不能占用另一级的额度。
for _, key in ipairs(KEYS) do
    redis.call('ZREMRANGEBYSCORE', key, '-inf', now)
end
if redis.call('ZCARD', KEYS[1]) >= tonumber(ARGV[3]) then return 'organisation' end
if redis.call('ZCARD', KEYS[2]) >= tonumber(ARGV[4]) then return 'endpoint' end

-- 同一许可同时占用两个名额。滚动更新时各实例的租期可能不同，键要覆盖最晚到期的成员。
for _, key in ipairs(KEYS) do
    redis.call('ZADD', key, expires, ARGV[1])
    local latest = redis.call('ZREVRANGE', key, 0, 0, 'WITHSCORES')
    redis.call('PEXPIREAT', key, tonumber(latest[2]) + 1000)
end
return 'granted'

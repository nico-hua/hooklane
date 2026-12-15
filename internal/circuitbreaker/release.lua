-- 释放只针对当前有效探测，不改变冷却期或计入统计；后继申请会分配新版本和新令牌。
local state = KEYS[1]
local clock = redis.call('TIME')
local now = clock[1] * 1000 + math.floor(clock[2] / 1000)
local current = redis.call('HMGET', state, 'state', 'version', 'probe_token', 'probe_until')
if current[1] ~= 'half_open' or current[2] ~= ARGV[1] or current[3] ~= ARGV[2]
    or tonumber(current[4]) <= now then return 0 end
redis.call('HSET', state, 'probe_token', '', 'probe_until', 0)
return 1

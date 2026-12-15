-- 只读脚本按 Redis 当前时间过滤过期桶，不改变计数、租约或 TTL。
local state, window = KEYS[1], KEYS[2]
local clock = redis.call('TIME')
local sec = tonumber(clock[1])
local now = sec * 1000 + math.floor(clock[2] / 1000)
local current = redis.call('HMGET', state, 'state', 'open_until')
local mode, deadline = current[1], tonumber(current[2]) or 0
if not mode then return {'closed', '0', '0', '0'} end
-- 冷却结束即可探测，但只有 Allow 有权实际领取资格。
if mode == 'open' and deadline <= now then mode = 'half_open' end
if mode ~= 'open' then deadline = 0 end
local width = tonumber(redis.call('HGET', window, 'width')) or 0
local counts = {s = 0, f = 0}
local fields = redis.call('HGETALL', window)
for i = 1, #fields, 2 do
    local kind, ts = string.match(fields[i], '^([sf])(%d+)$')
    if kind and tonumber(ts) > sec - width and tonumber(ts) <= sec then
        counts[kind] = counts[kind] + tonumber(fields[i+1])
    end
end
return {mode, tostring(counts.s), tostring(counts.f), tostring(deadline)}

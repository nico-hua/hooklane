-- 两个键使用同一端点哈希标签。版本使用随机值，键过期重建也不会复用旧版本。
local state, window = KEYS[1], KEYS[2]
local clock = redis.call('TIME')
local now = clock[1] * 1000 + math.floor(clock[2] / 1000)
local current = redis.call('HMGET', state, 'state', 'version', 'open_until', 'probe_until')
local mode, version = current[1], current[2]
if not mode then
    version = ARGV[1]
    redis.call('DEL', window)
    redis.call('HSET', state, 'state', 'closed', 'version', version,
        'opened_at', 0, 'open_until', 0, 'probe_token', '', 'probe_until', 0)
    mode = 'closed'
end
if not version then return redis.error_reply('missing version') end
if mode == 'closed' then
    redis.call('EXPIRE', state, ARGV[4])
    return {'closed', version, '0'}
end

-- 冷却未结束或探测仍有效时只返回剩余时长，拒绝的申请不能延长租约。
if mode ~= 'open' and mode ~= 'half_open' then return redis.error_reply('invalid state') end
local deadline = tonumber(mode == 'open' and current[3] or current[4])
if deadline > now then
    return {mode, '', tostring(deadline - now)}
end

-- 冷却到期、探测主动释放或崩溃超时后，由第一个调用者独占下一次探测。
redis.call('HSET', state, 'state', 'half_open', 'version', ARGV[1],
    'probe_token', ARGV[2], 'probe_until', now + tonumber(ARGV[3]))
redis.call('EXPIRE', state, ARGV[4])
return {'half_open', ARGV[1], '0'}

-- 仅接纳当前关闭版本或当前有效探测的结果。旧版本迟到时连统计也不更新。
local state, window = KEYS[1], KEYS[2]
local clock = redis.call('TIME')
local sec = tonumber(clock[1])
local now = sec * 1000 + math.floor(clock[2] / 1000)
local current = redis.call('HMGET', state, 'state', 'version', 'probe_token', 'probe_until')
local probe = ARGV[2] ~= ''
if current[2] ~= ARGV[1] then return 0 end
if probe then
    if current[1] ~= 'half_open' or current[3] ~= ARGV[2] or tonumber(current[4]) <= now then return 0 end
elseif current[1] ~= 'closed' then
    return 0
end

local success = ARGV[3] == '1'
-- 只有本次脚本真正切换到 Open 时才上报一次，旧版本、重复探测及普通窗口样本均返回零。
local opened = 0
local width, minimum, threshold = tonumber(ARGV[4]), tonumber(ARGV[5]), tonumber(ARGV[6])
-- 探测成功直接清空故障样本。失败探测计入窗口，同时重新开始完整冷却。
if probe and success then
    redis.call('DEL', window)
    redis.call('HSET', state, 'state', 'closed', 'version', ARGV[8], 'opened_at', 0,
        'open_until', 0, 'probe_token', '', 'probe_until', 0)
else
    -- 窗口包含当前秒及前 width-1 秒。维护滚动总数，同一秒的热路径不遍历历史桶。
    local stats = redis.call('HMGET', window, 'last', 'width', 'success', 'failure')
    local last = tonumber(stats[1])
    local s, f = tonumber(stats[3]) or 0, tonumber(stats[4]) or 0
    if not last or sec < last or sec - last >= width or tonumber(stats[2]) ~= width then
        redis.call('DEL', window)
        s, f = 0, 0
    else
        -- 只移出自上次写入以来越过窗口左界的秒桶。
        for i = last - width + 1, sec - width do
            local old = redis.call('HMGET', window, 's' .. i, 'f' .. i)
            s, f = s - (tonumber(old[1]) or 0), f - (tonumber(old[2]) or 0)
            redis.call('HDEL', window, 's' .. i, 'f' .. i)
        end
    end
    redis.call('HINCRBY', window, (success and 's' or 'f') .. sec, 1)
    if success then s = s + 1 else f = f + 1 end
    redis.call('HSET', window, 'last', sec, 'width', width, 'success', s, 'failure', f)
    redis.call('EXPIRE', window, width + 1)
    -- 用整数交叉相乘比较阈值，避免百分比舍入造成提前熔断。
    if probe or (s + f >= minimum and f * 100 >= threshold * (s + f)) then
        redis.call('HSET', state, 'state', 'open', 'version', ARGV[8],
            'opened_at', now, 'open_until', now + tonumber(ARGV[7]), 'probe_token', '', 'probe_until', 0)
        opened = 1
    end
end
redis.call('EXPIRE', state, ARGV[9])
return opened

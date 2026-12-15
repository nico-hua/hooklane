-- 每个端点只操作一个键。用 Redis 的微秒时钟和百万分之一枚令牌做整数运算。
local key = KEYS[1]
local rate, burst = tonumber(ARGV[1]), tonumber(ARGV[2])
local unit = 1000000
local clock = redis.call('TIME')
local now = tonumber(clock[1]) * unit + tonumber(clock[2])
local fields = redis.call('HMGET', key, 'tokens', 'last_refill_time')
local capacity = burst * unit
local balance, last = capacity, now

if fields[1] or fields[2] then
    -- 存量按新容量截断。封顶补充的时间跨度，防止长时间空闲导致乘法精度损失。
    last = tonumber(fields[2])
    balance = math.floor(tonumber(fields[1]) * unit + 0.5)
    local elapsed = math.min(math.max(0, now - last), math.ceil(capacity / rate))
    balance = math.min(capacity, balance + elapsed * rate)
end

-- 拒绝时仍保存小数余额。时钟回拨时不重复计算已经补充过的区间。
local wait = 0
if balance >= unit then
    balance = balance - unit
else
    wait = math.ceil((unit - balance) / rate)
end
local stamp = math.max(now, last)
redis.call('HSET', key, 'tokens', string.format('%.6f', balance / unit),
           'last_refill_time', string.format('%.0f', stamp))
-- 从空桶自然补满再多保留一秒，低频端点至少保留一分钟。
local ttl = math.ceil((capacity / rate + stamp - now) / 1000) + 1000
redis.call('PEXPIRE', key, math.max(60000, ttl))
return wait

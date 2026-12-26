-- 仅移除本次申请生成的成员，旧 Worker 迟到或重复释放不会影响其他投递。
redis.call('ZREM', KEYS[1], ARGV[1])
redis.call('ZREM', KEYS[2], ARGV[1])
return 1

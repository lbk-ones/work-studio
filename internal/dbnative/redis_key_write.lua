-- Validate the observed item and mutate it in one Redis operation. Never use
-- user-supplied command names or interpolate keys/values into the script.
local key = KEYS[1]
local op, kind, ttl, field, value, score, previous, previousScore, marker = unpack(ARGV, 1, 9)
local actual = redis.call('TYPE', key).ok
local changed = redis.error_reply('WS Redis 数据已变化，请刷新后重试')
local duplicate = redis.error_reply('WS 同名 Redis 键、字段或成员已存在')
local denied = redis.error_reply('WS Redis ACL 未授权完成该操作所需的全部命令')

-- Scripts are isolated but Redis does not roll back on a command error.
-- Check access to the second command before issuing the first mutation.
local function allowed(...)
    return not redis.acl_check_cmd or redis.acl_check_cmd(...)
end

if op == 'create' then
    if actual ~= 'none' then return duplicate end
    if ttl ~= '-1' and not allowed('EXPIRE', key, ttl) then return denied end
elseif actual == 'none' then
    return redis.error_reply('WS Redis 键不存在或已过期')
elseif actual ~= kind then
    return changed
end

if op == 'rename' then
    if redis.call('RENAMENX', key, KEYS[2]) == 0 then return duplicate end
elseif op == 'expire' then
    if ttl == '-1' then redis.call('PERSIST', key) else redis.call('EXPIRE', key, ttl) end
elseif op == 'create' or op == 'add' then
    if kind == 'string' then
        redis.call('SET', key, value)
    elseif kind == 'hash' then
        if redis.call('HSETNX', key, field, value) == 0 then return duplicate end
    elseif kind == 'set' then
        if redis.call('SADD', key, value) == 0 then return duplicate end
    elseif kind == 'zset' then
        if redis.call('ZADD', key, 'NX', score, value) == 0 then return duplicate end
    elseif kind == 'list' then
        redis.call('RPUSH', key, value)
    elseif kind == 'stream' then
        redis.call('XADD', key, '*', unpack(ARGV, 10))
    end
    if op == 'create' and ttl ~= '-1' then redis.call('EXPIRE', key, ttl) end
elseif kind == 'string' then
    if redis.call('STRLEN', key) ~= #previous or redis.call('GET', key) ~= previous then return changed end
    redis.call('SET', key, value, 'XX', 'KEEPTTL')
elseif kind == 'hash' then
    if redis.call('HSTRLEN', key, field) ~= #previous or redis.call('HGET', key, field) ~= previous then return changed end
    if op == 'remove' then redis.call('HDEL', key, field) else redis.call('HSET', key, field, value) end
elseif kind == 'list' then
    if redis.call('LINDEX', key, field) ~= previous then return changed end
    if op == 'remove' then
        -- LREM by value would delete the wrong duplicate. Mark this position only.
        if redis.call('LPOS', key, marker) then return changed end
        if not allowed('LREM', key, 1, marker) then return denied end
        redis.call('LSET', key, field, marker)
        redis.call('LREM', key, 1, marker)
    else
        redis.call('LSET', key, field, value)
    end
elseif kind == 'set' or kind == 'zset' then
    local sorted = kind == 'zset'
    local remove = sorted and 'ZREM' or 'SREM'
    if sorted then
        if redis.call('ZSCORE', key, previous) ~= previousScore then return changed end
    elseif redis.call('SISMEMBER', key, previous) == 0 then return changed end
    if op == 'remove' then
        redis.call(remove, key, previous)
    elseif value ~= previous then
        -- Add first so replacing the sole member keeps the key's expiry.
        if not allowed(remove, key, previous) then return denied end
        local n
        if sorted then n = redis.call('ZADD', key, 'NX', score, value)
        else n = redis.call('SADD', key, value) end
        if n == 0 then return duplicate end
        redis.call(remove, key, previous)
    elseif sorted then
        redis.call('ZADD', key, 'XX', score, value)
    end
elseif kind == 'stream' then
    local entries = redis.call('XRANGE', key, field, field, 'COUNT', 1)
    if #entries ~= 1 or #entries[1][2] ~= #ARGV-9 then return changed end
    for i, item in ipairs(entries[1][2]) do
        if item ~= ARGV[i+9] then return changed end
    end
    redis.call('XDEL', key, field)
end
if op == 'remove' and redis.call('TYPE', key).ok == 'none' then return 0 end
return 1

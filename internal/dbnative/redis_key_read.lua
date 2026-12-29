-- A SCAN count is a hint. Packed hashes and sets can return the whole key.
-- Pass only this page to the client and resume within a batch if necessary.
local key, kind, cursor = KEYS[1], ARGV[1], ARGV[2]
local limit, budget = tonumber(ARGV[3]), tonumber(ARGV[4])
local size = {hash='HLEN', list='LLEN', set='SCARD', zset='ZCARD', stream='XLEN'}
local ttl = redis.call('TTL', key)
if ttl == -2 then return redis.error_reply('WS Redis 键不存在或已过期') end
if redis.call('TYPE', key).ok ~= kind then return redis.error_reply('WS Redis 键类型已变化，请刷新') end
local total = redis.call(size[kind], key)
local result = {kind, ttl, total, ''}

local function append(field, value, score, bytes)
    budget = budget - (bytes or (#field + #value + #score))
    if budget < 0 or #result >= limit + 4 then return false end
    result[#result + 1] = {field, value, score}
    return true
end

if kind == 'hash' or kind == 'set' then
    local start, skip = string.match(cursor, '^(%d+):(%d+)$')
    start = start or cursor
    local step = kind == 'hash' and 2 or 1
    local scan = redis.call(kind == 'hash' and 'HSCAN' or 'SSCAN', key, start, 'COUNT', 100)
    result[4] = scan[1] == '0' and '' or scan[1]
    for i = (tonumber(skip) or 0) * step + 1, #scan[2], step do
        local field = step == 2 and scan[2][i] or ''
        if not append(field, scan[2][i+step-1], '') then
            result[4] = start .. ':' .. ((i-1)/step)
            break
        end
    end
elseif kind == 'stream' then
    local entries = redis.call('XRANGE', key, cursor == '0' and '-' or cursor, '+', 'COUNT', limit+1)
    for _, entry in ipairs(entries) do
        local bytes = 0
        for _, value in ipairs(entry[2]) do bytes = bytes + #value + 3 end
        if not append(entry[1], entry[2], '', bytes) then
            result[4] = entry[1]
            break
        end
    end
else
    local offset = tonumber(cursor)
    local values
    if kind == 'list' then
        values = redis.call('LRANGE', key, offset, offset + limit - 1)
    else
        values = redis.call('ZRANGE', key, offset, offset + limit - 1, 'WITHSCORES')
    end
    local step = kind == 'list' and 1 or 2
    for i = 1, #values, step do
        local field = step == 1 and tostring(offset) or ''
        if not append(field, values[i], step == 2 and values[i+1] or '') then break end
        offset = offset + 1
    end
    if offset < total then result[4] = tostring(offset) end
end
if budget < 0 and #result == 4 then return redis.error_reply('WS Redis 单条数据过大，无法安全编辑') end
return result

// The server maps these short IDs to fixed instructions. The examples are
// editable user text, never hidden parameters or automatically sent prompts.
export const assistantScenes = {
  chat: { label: '自由问答', hint: '输入问题，@ 引用表，/ 搜索场景…' },
  generate: { label: '生成查询', hint: '例如，找出近七天销售额最高的十件商品' },
  create_table: { label: '生成建表语句', hint: '例如，创建订单表，含主键、客户、金额、创建时间和字段备注' },
  explain: { label: '解释 SQL', hint: '可补充想了解的部分，例如窗口函数的作用' },
  optimize: { label: '优化 SQL', hint: '可补充数据量、慢在哪一步或需要保留的条件' },
  debug: { label: '排查报错', hint: '描述异常、预期结果或粘贴已脱敏的报错' },
  review: { label: '审查风险', hint: '检查重复行、空值、锁、误更新或方言兼容问题' },
  index: { label: '索引建议', hint: '可补充常见筛选条件、排序和已有索引' },
  plan: { label: '解读执行计划', hint: '粘贴已脱敏的执行计划片段，定位慢查询瓶颈' },
  rewrite: { label: '转换方言', hint: '说明目标数据库和版本，例如改写为 PostgreSQL' },
  report: { label: '业务报表', hint: '描述指标、维度和周期，例如按渠道计算近三个月的复购率' },
  quality: { label: '质量与对账', hint: '描述查重、缺失检查或要比对的两张表和关联键' },
  design: { label: '数据建模', hint: '描述实体和关系，例如设计支持部分退款的订单模型' },
  dictionary: { label: '数据字典', hint: '引用表结构，或描述要整理的表与字段' },
  test: { label: '生成测试用例', hint: '描述业务规则或引用 SQL，生成边界用例和预期结果' },
} as const
export type AssistantAction = keyof typeof assistantScenes

export function sceneLabel(action: string) {
  return Object.hasOwn(assistantScenes, action) ? assistantScenes[action as AssistantAction].label : '自由问答'
}

export const sceneGroups: { name: string; actions: AssistantAction[] }[] = [
  { name: '开发与排查', actions: ['generate', 'create_table', 'explain', 'optimize', 'debug', 'review', 'index', 'plan', 'rewrite'] },
  { name: '业务与分析', actions: ['report', 'quality', 'design', 'dictionary', 'test', 'chat'] },
]

export const assistantExamples: { label: string; action: AssistantAction; text: string }[] = [
  { label: '销售趋势', action: 'report', text: '按月统计近一年的销售额、订单数和客单价，计算环比，并补齐没有订单的月份。' },
  { label: '用户留存', action: 'report', text: '按注册日期分组，计算次日、7 日和 30 日留存率，排除观察期不足的用户。' },
  { label: '转化漏斗', action: 'report', text: '按渠道分析浏览、加购、下单和支付的转化漏斗，要求同一用户按顺序在 24 小时内完成。' },
  { label: '客户分层', action: 'report', text: '按最近消费时间、消费频率和消费金额对客户做 RFM 分层，解释分层标准。' },
  { label: '库存预警', action: 'generate', text: '结合可用库存、近 30 天的日均销量和采购到货周期，找出需要补货的商品。' },
  { label: '订单对账', action: 'quality', text: '按订单号核对订单、支付和退款，区分单边缺失、重复支付和金额不一致，兼顾分次退款。' },
  { label: '查重与缺失', action: 'quality', text: '检查关键字段的空值、重复和异常分布，按问题类型给出只读检查 SQL 和结果解释。' },
  { label: '权限模型', action: 'design', text: '设计多租户的用户、角色、权限与组织关系，考虑数据隔离、唯一性和权限回收。' },
  { label: '慢查询排查', action: 'debug', text: '查询在高峰期变慢。请给出区分锁等待、扫描量、统计信息和资源争用的排查步骤。' },
  { label: '学习窗口函数', action: 'chat', text: '用一个小型示例对比 ROW_NUMBER、RANK 和 DENSE_RANK 在并列排名时的区别。' },
  { label: '渠道投放', action: 'report', text: '按渠道和投放批次计算获客成本、付费转化率和首月投入产出比，处理同一用户被多个渠道触达的情况。' },
  { label: '订阅续费', action: 'report', text: '按月拆解订阅收入的新增、续费、升级、降级和流失，说明跨月订单和退款的归属。' },
  { label: '商品排行', action: 'generate', text: '查询每个品类销售额最高的 3 个商品，保留并列名次，并计算各商品在品类内的销售占比。' },
  { label: '工单时效', action: 'report', text: '按团队统计工单首次响应时长、解决时长的中位数和 P95，列出超时率并区分未关闭工单。' },
  { label: '连续活跃', action: 'generate', text: '找出近 30 天连续登录至少 7 天的用户，输出最长连续天数和起止日期，去除同一天的重复登录。' },
  { label: '异常波动', action: 'quality', text: '用过去 4 周同一星期几的数据作基准，识别每日订单量的异常波动，排除缺数和基准为零的情况。' },
  { label: '迁移核对', action: 'quality', text: '为迁移前后的两张表设计只读核对 SQL，比较记录数、主键差集、空值和金额精度，给出分批核对办法。' },
  { label: '慢变维处理', action: 'design', text: '设计保留用户属性历史的维度表，说明有效期、迟到数据和快照回溯的处理，给出查询某时点状态的示例。' },
  { label: '增量同步', action: 'design', text: '为按更新时间增量同步的任务设计游标和去重策略，考虑相同时间戳、迟到更新、重试和删除记录。' },
  { label: '分页优化', action: 'optimize', text: '改为按稳定的复合排序键做游标分页，保持筛选条件，考虑重复值和翻页过程中新增的数据。' },
  { label: '死锁排查', action: 'debug', text: '并发更新时偶尔出现死锁。如何根据脱敏的锁等待信息重建冲突顺序，缩短事务并验证修复？' },
  { label: '上线前审查', action: 'review', text: '检查这次变更的锁表风险、大表重写、兼容性和回滚条件，给出上线前后的只读验证步骤。' },
  { label: '边界用例', action: 'test', text: '用合成数据覆盖月末、跨年、空值和重复关联键，给出一条可以独立验证计算口径的只读查询和预期结果。' },
  { label: '事务隔离', action: 'chat', text: '用两个并发事务的时间线解释脏读、不可重复读和幻读，说明当前数据库默认隔离级别下需要注意的情况。' },
]

export function availableFollowups(action: string, answer: string) {
  switch (action) {
    case 'create_table': case 'design': case 'dictionary':
      return ['补充字段备注', '检查约束和索引', '生成示例查询']
    case 'report': case 'quality':
      return ['核对统计口径', '增加环比和同比', '检查重复计数']
    case 'optimize': case 'index': case 'plan': case 'debug': case 'review':
      return ['给出完整 SQL', '对比修改前后', '如何验证效果？']
    case 'chat':
      if (/(?:^|\n)\s*CREATE\s+TABLE\b/i.test(answer)) return ['补充字段备注', '检查约束和索引', '生成示例查询']
      if (/(?:^|\n)\s*(?:SELECT|WITH)\b/i.test(answer)) return ['解释这段 SQL', '进一步优化', '补充测试用例']
      return ['举个例子', '补充边界情况', '如何验证？']
    default: return ['解释这段 SQL', '进一步优化', '补充测试用例']
  }
}

export function canAsk(action: AssistantAction, question: string, sql: string, tables: number) {
  if (action === 'explain' || action === 'optimize') return !!sql.trim()
  if (action === 'generate' || action === 'create_table') return !!question.trim()
  return !!question.trim() || !!sql.trim() || action === 'dictionary' && tables > 0
}

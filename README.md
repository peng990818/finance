# Finance Bucket Screener（六段式商业模式分桶 · 零权重排序 · DeepSeek 建仓投研系统）

基于 **Go（纯标准库、零外部依赖）** 实现的多市场量化基本面筛选与 AI 投研系统，严格围绕 **「六维数据收集 → 配置化硬剔除 → 商业模式分桶 → 零权重排序 → DeepSeek 大模型建仓分析 → 形成投资文档」** 六段式架构构建。

详细接口规范、指标字典与配置手册请参阅 **[docs/PIPELINE_AND_CONFIG.md](docs/PIPELINE_AND_CONFIG.md)**。

---

## 核心六段式流水线

```text
┌────────────────────────────────────────────────────────────────┐
│ 1. 数据收集 (A股 / 美股 / 可扩展新市场)                        │ ← Go MarketCollector 接口
│    [现金流量表]     [资产负债表]       [利润表]                │   每个市场独立一套获取实现
│    [行情估值快照]   [分红回购记录]     [股价相关信息]          │
└──────────────────────────────┬─────────────────────────────────┘
                               ▼
┌────────────────────────────────────────────────────────────────┐
│ 2. 硬剔除 (按市场独立配置: configs/{cn,us}/hard_reject.json)   │ ← 只砍真正的毒药和不可比较标的
│    ST退市 / 金融不可比 / 资不抵债 / 长期失血 / 存贷双高 / SBC  │
└──────────────────────────────┬─────────────────────────────────┘
                               ▼
┌────────────────────────────────────────────────────────────────┐
│ 3. 商业模式分桶 (允许一标的多桶: configs/{cn,us}/buckets/*.json)│ ← 每个市场×每个模式独立配置
│   [稳健现金牛]      [高护城河/生意模式好]      [高成长/战未来] │
│   稳定分红/净回购       轻资产高盈利           高景气扩张复利  │
└──────────────────────────────┬─────────────────────────────────┘
                               ▼
┌────────────────────────────────────────────────────────────────┐
│ 4. 零权重排序 (正交 5 因子: configs/{cn,us}/ranking.json)      │ ← 消除共线性隐性权重
│    筛选每个桶内前 5 名的股票，允许一支标的同时写入多桶         │
└──────────────────────────────┬─────────────────────────────────┘
                               ▼
┌────────────────────────────────────────────────────────────────┐
│ 5. LLM 大模型分析 (项目内置 DeepSeek 引擎: internal/llm)       │ ← 综合三表轨迹、分红回购、估值
│    穿透周期伪装，结合股价分位与支撑位给出三段式建仓建议        │   与日K线结构生成实盘建仓计划
└──────────────────────────────┬─────────────────────────────────┘
                               ▼
┌────────────────────────────────────────────────────────────────┐
│ 6. 形成投资文档 (internal/docgen -> data/investment_doc_*.md)  │ ← 自动输出完整 Markdown 投研文档
└────────────────────────────────────────────────────────────────┘
```

---

## 快速开始

### 1. 构建与测试

```bash
make build
make test
```

### 2. 配置 DeepSeek（读取项目 `.env`）

确保 `.env` 中已配置 DeepSeek 参数（与项目原有配置完全兼容）：

```env
AI_PROVIDER=openai
AI_BASE_URL=https://api.deepseek.com
AI_API_KEY=your_deepseek_api_key
AI_MODEL=deepseek-flash
AI_THINKING=enabled
AI_REASONING_EFFORT=high
AI_TIMEOUT_SECONDS=120
```

### 3. 数据同步与六段式投研运行

```bash
# 阶段 1：同步全市场多年度三表与分红数据
./bin/sync -market cn -years 2016..2025
./bin/sync -market us -years 2016..2025

# 阶段 2~6：执行 A 股全链路筛选 + DeepSeek 深度分析 + 生成投资文档
./bin/screen -market cn

# 执行美股全链路筛选（-offline 可复用本地缓存行情极速运行）
./bin/screen -market us -offline

# 单只股票六段式穿透诊断 + DeepSeek 建仓计划
./bin/screen -symbol 600519.SH

# 跳过 LLM 仅快速查看前四阶段量化分桶与零权重排序结果
./bin/screen -market cn -llm=false
```

运行完成后自动输出：
- **A 股投资文档**：`data/investment_doc_cn.md`（及结构化数据 `data/screen_result_cn.json`）
- **美股投资文档**：`data/investment_doc_us.md`（及结构化数据 `data/screen_result_us.json`）

### 4. 参数稳定性验证与 10 年历史回测

```bash
# ±20% 参数与权重扰动稳定性验证（输出 data/sensitivity_report.md）
./bin/sensitivity -market all -delta 0.20 -trials 300

# 10 年（2016-12 ~ 2026-12）牛熊穿越历史回测（输出 data/backtest_10y_report.md）
# 涵盖：稳健现金牛回撤防御与熊市分红维持、高护城河深蹲修复天数、高成长止损线网格寻优
./bin/backtest -market all
```

### 5. HTTP REST API 服务

```bash
make run-server
```

| 方法 | 路径 | 说明 |
| :--- | :--- | :--- |
| `GET` | `/health` | 服务健康状态、已注册市场采集器、分桶数与当前 LLM 模型 |
| `GET` | `/api/v1/markets` | 查看所有已注册的市场数据收集接口 |
| `GET` | `/api/v1/configs` | 查看当前生效的硬剔除、商业模式分桶与零权重排序配置 |
| `GET` | `/api/v1/screen?market=CN&llm=true` | 执行全链路筛选并返回 JSON 结果（含 DeepSeek 建仓建议） |
| `GET` | `/api/v1/screen/doc?market=CN&llm=true` | 直接获取生成的 Markdown 投资文档 |
| `GET` | `/api/v1/stocks/{symbol}?llm=true` | 单股六维数据、排雷分桶诊断与 DeepSeek 建仓方案 |

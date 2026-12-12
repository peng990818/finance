# 六段式商业模式筛选 · 零权重排序 · DeepSeek 投研手册

本文档说明系统的六个核心阶段、Go 接口扩展规范、可配置指标字典及 LLM 建仓文档生成机制。

---

## 1. Stage 1：六维数据收集接口 (`internal/collector`)

每个市场通过实现 `collector.MarketCollector` 接口（[collector.go](../internal/collector/collector.go)），统一提供六大维度数据：

1. **利润表 (`IncomeStatement`)**：营收、毛利、营业利润、利润总额、归母净利、扣非归母净利、利息收支、折旧摊销。
2. **资产负债表 (`BalanceSheet`)**：总资产、流动资产、货币资金、应收账款、存货、商誉、总负债、有息负债、归母净资产、总股本。
3. **现金流量表 (`CashFlowStatement`)**：经营活动现金流净额 `OCF`、资本开支 `CapEx`、自由现金流 `FCF`、派息与回购支出、股权激励 `SBC`。
4. **行情估值快照 (`QuoteSnapshot`)**：实时/缓存股价、总市值、`PE`、`PB`。
5. **分红回购记录 (`DividendBuybackRecord`)**：历年现金分红总额、每股股息、分红率、FCF 派息率、回购金额与股本变动。
6. **股价相关信息 (`PriceActionInfo`)**：基于近 252 个交易日 K 线提取的 52 周高低点及分位、距高点回撤、`MA20/60/120/200`、`RSI(14)`、120 日支撑位、252 日强支撑位、年化波动率与阶段涨跌幅。

---

## 2. 按市场独立隔离的配置体系 (`configs/{cn,us}/`)

考虑到 A 股（红利税阶梯免征、非经常性损益多、存贷双高风险）与美股（股息双重征税偏好注销式回购、库藏股压低账面净资产、高额 SBC 股权激励）制度差异巨大，系统采用 **一市场一目录** 的完全独立配置：

```text
configs/
├── cn/                           # A股独立配置套系
│   ├── hard_reject.json          # A股毒药与不可比标的剔除
│   ├── ranking.json              # A股零权重排序全局参数
│   └── buckets/
│       ├── cash_cow.json         # A股稳健现金牛（正交5因子）
│       ├── high_moat.json        # A股高护城河/生意模式好（正交5因子）
│       └── high_growth.json      # A股高成长/战未来（正交5因子）
└── us/                           # 美股独立配置套系
    ├── hard_reject.json          # 美股毒药剔除（豁免回购负净资产、刚性扣SBC）
    ├── ranking.json              # 美股零权重排序全局参数
    └── buckets/
        ├── cash_cow.json         # 美股稳健现金牛（股息+扣SBC净回购综合回报正交5因子）
        ├── high_moat.json        # 美股高护城河（含缩股复利正交5因子）
        └── high_growth.json      # 美股高成长（含扣SBC后FCF转化正交5因子）
```

---

## 3. Stage 2：配置化硬剔除 (`configs/{market}/hard_reject.json`)

遵循 **「砍掉有明显财务硬伤的股票，只砍真正的毒药和不可比较标的」** 原则：
- **不可比较标的**：ST / \*ST / 退市整理股、金融业特殊资产负债表公司（`exclude_financial: true`，可配）、少于 4 年完整年报的新股、缺资产负债表或空壳极微盘股（A 股营收 `< 5 亿元` / 美股 `< $5000 万`）。
- **真正的财务毒药**：资不抵债（净资产 `<= 0`）、当期归母或扣非亏损（`<= 0`）、长期经营失血（3 年累计净现比 `< 0.50`）、极高杠杆或违约高危（资产负债率 `> 80%` 或利息覆盖 `< 1.5x`）、巨额商誉炸弹（商誉/净资产 `> 40%`）、A 股存贷双高舞弊异常、恶性增发或高管巨额 SBC 抽血稀释。

---

## 4. Stage 3 & Stage 4：商业模式分桶与正交 5 因子零权重排序

每个桶严格精选 **5 个在经济含义上互不重叠（正交）的核心维度**（避免同类增速或利润率指标堆叠造成隐性高权重），按桶内等权百分位均值 $S_i = \frac{1}{5}\sum_{k=1}^5 p_{i,k}$ 筛选前 5 名：

- **A股正交 5 因子**：
  - `cash_cow`：`dividend_yield_3y_avg` (desc) + `dividend_cagr_5y` (desc) + `fcf_payout_ratio` (asc) + `roe_5y_avg` (desc) + `roe_std` (asc)
  - `high_moat`：`roic_3y_avg` (desc) + `capex_to_ocf` (asc) + `fcf_to_ni_3y` (desc) + `roe_min` (desc) + `gross_margin_std` (asc)
  - `high_growth`：`revenue_cagr_3y` (desc) + `revenue_yoy` (desc) + `operating_margin_delta` (desc) + `roic` (desc) + `ocf_to_ni_3y` (desc)
- **美股正交 5 因子**：
  - `cash_cow`：`total_shareholder_yield` (desc) + `dividend_cagr_5y` (desc) + `fcf_payout_ratio` (asc, 扣SBC) + `roic_3y_avg` (desc) + `gross_margin_std` (asc)
  - `high_moat`：`roic_3y_avg` (desc) + `capex_to_ocf` (asc) + `fcf_to_ni_3y` (desc, 扣SBC) + `annual_dilution_rate` (asc, 负值代表净注销缩股) + `gross_margin_std` (asc)
  - `high_growth`：`revenue_cagr_3y` (desc) + `revenue_yoy` (desc) + `operating_margin_delta` (desc) + `roic` (desc) + `fcf_to_ni_3y` (desc, 扣SBC)

---

## 5. Stage 5：LLM 大模型深度分析 (`internal/llm`)

对所有桶的前 5 名去重后（若同一股票入选多桶，自动合并多桶排名上下文，避免重复消耗 Token），将该公司的：
- 基本档案（行业、国有/民企属性、实际控制人、主营业务全景）
- 入选分桶及各排序因子桶内排名
- 近 10 年完整三表核心数据轨迹（营收、毛利率、归母/扣非净利、OCF、CapEx、FCF、有息负债、净资产、ROE）
- 历年分红与回购明细
- 实时估值快照（现价、市值、PE、PB、FCF 收益率、股息率、PEG）
- 近 1 年日 K 线技术结构（52 周高低点及分位、回撤、均线、RSI、支撑与强支撑位）

一并输入项目中配置的 **DeepSeek** 模型，输出客观操作评级（`积极建仓 / 分批低吸 / 观察等待回调 / 暂缓规避`）、理想建仓价格区间、建议单票仓位上限及**三段式分批建仓触发价与执行条件**，并持久化缓存于 `data/llm_cache_{market}.json`（可通过 `-refresh-llm` 强制重刷）。

---

## 6. Stage 6：形成投资文档 (`internal/docgen`)

由 [markdown.go](../internal/docgen/markdown.go) 将全链路漏斗统计、多桶共振标的、三桶对比总表、多年三表演进表与 DeepSeek 分批建仓方案自动组装输出为完整投研文档 `data/investment_doc_{cn,us}.md`。

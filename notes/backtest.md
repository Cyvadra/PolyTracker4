编写一个python脚本，用于分析`monitor.sqlite`，模拟交易策略，并在历史数据上回测。

注意事项：

- 各类阈值等参数，统一在文件头部定义，以便修改和回测调参

- 各类判断条件，定义为独立函数，以便组合调用

- 命令行的日志中，标明开仓/平仓的具体原因

- 定义 vwsharpe_diff = vwsharpe_up - vwsharpe_down

数据查询方式：
select `created_at`, `slug_name`, `price_up`, `price_down`, `vw_sharpe_up`, `vw_sharpe_down` from `market_snapshots` order by `created_at` asc;

数据示例：
2026-01-10 21:47:42.041603268+09:00	btc-updown-15m-1768049100	0.52	0.47	0.26	-0.44


开仓条件（或）：

- vwsharpe_diff 上穿 0.1，且price <= 0.62，开仓UP BUY； 下穿-0.1，且price <= 0.62，开仓DOWN BUY

- vwsharpe_diff >= 0.62，且up price <= 0.62，开仓UP BUY； vwsharpe_diff <= -0.62，且down price <= 0.62，开仓DOWN BUY

- vwsharpe_diff >= 0.1，且up price <= 0.38，开仓UP BUY； vwsharpe_diff <= -0.1，且down price <= 0.38，开仓DOWN BUY

- vwsharpe_diff >=0.1，且 (vwsharpe_up_current - vwsharpe_up_prev) > 0.5， 即vwsharpe_up涨幅大于0.5，开仓buy； down侧相同

- 注意记录开仓时的方向、双边vwsharpe、vwsharpe_diff、开仓价

平仓条件（或）：

- vwsharpe_diff < 0 ，平仓（SELL）up； vwsharpe_diff > 0， 平仓down

- 持仓侧的vwsharpe，相比开仓时，降低了20%以上 例如 (vwsharpe_up_current - vwsharpe_up_position_open) / vwsharpe_up_position_open < -0.2， 平多

- 或当前时间距离event结束时间<60秒（结束时间=slug中的时间戳+15分钟），执行平仓。反方向逻辑相同。

其他：

- 交易品种为期权，到期即作废，无需考虑unrealized pnl。

- 当up/down的price/vwsharpe，任一项为0.00或nan，忽略交易。

- 开仓量固定为10美元，除以开仓price（算上滑点）得到size

- 同时最多持仓单个方向固定金额，即平仓前不再重复开仓。

- 特殊情况，回测数据缺失，下一帧数据已经是新的slug，也执行平仓，平仓价为当前slug的最新价格，注意不要搞错event。

- 开仓或平仓的交易slippage，均设置为0.01

- 绘制回测的净值曲线等plots，将结果和图片保存到output目录下






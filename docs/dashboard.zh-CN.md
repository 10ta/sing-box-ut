# 面板（dashboard）

[English](dashboard.md) · **简体中文**

每个 release 还会构建上游的网页面板 [sing-box-dashboard](https://github.com/SagerNet/sing-box-dashboard)，由 sing-box 自己的 `api` 服务提供，不再需要 Clash API 或外部面板。在上游基础上加了：

- 右键节点卡片（触屏长按）：直接测这个节点，不弹菜单。
- 右键组卡片的空白处、标题栏或收起时的圆点：测整组。内核会逐层进入嵌套的组。组里每个节点都转圈，直到它自己的结果回来；结果逐个节点到达（官方内核要等组里最慢的节点回应或 15 秒超时后，才一次性显示整组结果）。
- 左键组的标题栏或收起时的圆点：展开或收起（1.15.0-beta.3 起上游自带，替换了我们的实现）。
- 点节点的延迟（没测过时是“—”）：对这个节点做一次[质量测试](groups.zh-CN.md)。显示“中位 ms · 丢包 %”，按分数着色；悬停提示里有 p90、抖动和样本数，⚠ 表示 `ut_quality` 或 `ut_balance` 暂不使用这个成员。带 `ut_reroute` 的节点，这次测试还会检查它的通路：徽章末尾出现 ⇄N（N 为累计切换次数），悬停提示里显示当前通路和新试通路的结果，以及新连接是否已经换过去。组的 URL 测试按钮旁的图标对整组做质量测试，逐个节点出结果。
- **设置 → 偏好**（`#/settings/preferences`）：背景图片（URL 或本地文件），以及卡片不透明度、背景模糊和遮罩；还有测速地址，默认 `https://cp.cloudflare.com`；以及每次质量测试的样本数，默认 10（3 到 30）。
- 在浏览器里，面板的实时更新（组、状态、日志等）走 WebSocket，不再占着一直打开的 HTTP 请求。浏览器对同一主机只开 6 个 HTTP/1.1 连接（所有标签页共用），以前这些更新会把连接占满，测速请求要等好几秒才发得出去。如果中间的代理不转发 WebSocket，各个更新会退回原来的方式。

测速地址用于单个节点和 selector 组。`urltest` 组仍用它自己配置里的 `url`，因为它要根据这些结果选节点；没配 `url` 时用 sing-box 的默认值 `https://www.gstatic.com/generate_204`。面板通过请求头 `X-UT-URLTest-URL` 发送这个地址，用 `X-UT-URLTest-Samples` 请求质量测试；内核把结果放进它本来就在推送的组数据里（一个其他客户端会跳过的未知 protobuf 字段）。官方内核会忽略这个头、用默认地址；如果从别的源（origin）跨域连接官方内核，它会拒绝这个头（CORS），测速失败。

把 `api` 服务的面板指向 `dashboard-pages` 分支，每个 release 都会更新它（GitHub 不能直连时加上 `http_client`）：

```json
"services": [
  {
    "type": "api",
    "tag": "dashboard-in",
    "listen": "0.0.0.0",
    "listen_port": 9010,
    "dashboard": {
      "enabled": true,
      "path": "dashboard",
      "download_url": "https://github.com/10ta/sing-box-ut/archive/refs/heads/dashboard-pages.zip",
      "update_interval": "1d"
    }
  }
]
```

然后打开 `http://<主机>:9010/dashboard/`。内核必须是本仓库的构建（侧栏显示的是内核的版本）：官方内核换了 URL 之后，要等 `update_interval` 过完才会换掉旧文件，而且不认测速地址。不管哪个内核，想马上换成新面板：停掉 sing-box，删掉 `path` 目录，再启动。想固定版本，就改用某个 release 里的 `sing-box-dashboard_<版本>.zip`。面板取自同一 sing-box 版本的 Windows 客户端所带的那个提交，所以它的 API 和内核一致；SFW 里也有同样的改动。

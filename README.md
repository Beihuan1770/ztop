# ztop

中文终端进程与资源监控工具，类 top 的中文交互界面：资源总览（CPU/内存/多分区磁盘/网络，含负载告警）、趋势图、进程搜索/排序/筛选、进程详情、监听端口、进程树、结束进程。

## 安装

**RPM 系（BCLinux / openEuler / CentOS）**

```bash
wget https://github.com/Beihuan1770/ztop/releases/download/v0.1.8/ztop-0.1.8-1.x86_64.rpm
rpm -ivh ztop-0.1.8-1.x86_64.rpm
```

**Debian 系（Ubuntu / Debian）**

```bash
wget https://github.com/Beihuan1770/ztop/releases/download/v0.1.8/ztop_0.1.8-1_amd64.deb
apt install ./ztop_0.1.8-1_amd64.deb
```

非 root 用户请在命令前加 `sudo`。

## 升级

直接覆盖升级，**无需先卸载**。

**RPM 系**

```bash
wget https://github.com/Beihuan1770/ztop/releases/download/v0.1.8/ztop-0.1.8-1.x86_64.rpm
rpm -Uvh ztop-0.1.8-1.x86_64.rpm
```

**Debian 系**

```bash
wget https://github.com/Beihuan1770/ztop/releases/download/v0.1.8/ztop_0.1.8-1_amd64.deb
apt install ./ztop_0.1.8-1_amd64.deb
```

说明：`rpm -Uvh` 未安装时会安装，已安装旧版本时会直接升级；`apt install ./xxx.deb` 同样会覆盖升级。

升级后验证版本：

```bash
ztop --version
```

卸载：

```bash
rpm -e ztop        # RPM 系
sudo dpkg -r ztop  # Debian 系
```

## 使用

```bash
ztop                         # 打开交互界面
ztop --once                  # 输出一帧纯文本快照后退出
ztop --once --top 5          # 快照只显示前 5 个进程
ztop --json                  # 输出 JSON 快照（脚本 / 巡检用）
ztop --once --filter java    # 只显示 Java 服务（进程名以 .jar 结尾）
ztop --once --filter high    # 只显示高占用进程（CPU ≥ 30% 或 内存 ≥ 10%）
ztop --once --filter zombie  # 只显示僵尸进程
ztop --interval 1s           # 设置刷新间隔（默认 2s，最小 500ms）
ztop --version               # 显示版本号
```

### 快捷键

| 按键 | 作用 |
|:--|:--|
| `/` | 搜索进程（命令 / 用户 / PID，输入即过滤） |
| `c` | 按 CPU 占用排序 |
| `m` | 按内存占用排序 |
| `i` | 按 PID 排序 |
| `f` | 筛选：全部 → 高占用 → 僵尸进程 → Java 服务（筛选后自动按 CPU 排序） |
| `↑` / `↓`（或 `k` / `j`） | 选择进程 |
| `←` / `→` | 左右滚动查看选中进程的完整命令 |
| `Enter` | 查看选中进程详情（工作目录 / 可执行文件 / 应用路径 / 监听端口 / 完整命令） |
| `t` | 切换进程树视图（搜索 / 排序 / 筛选会自动返回列表） |
| `K` | 结束选中进程（大写 K 弹确认框，`Y` 确认 / `N` 取消，不区分大小写；只发送 SIGTERM，PID 1 / 内核线程 / 僵尸进程 / ztop 自身不可结束） |
| `PgUp` / `PgDn` | 翻页 |
| `g` / `G` | 跳到顶部 / 底部 |
| `Esc` | 清空搜索 |
| `r` | 立即刷新 |
| `?` | 帮助 |
| `q` | 退出 |

结束进程需要两步确认：选中进程按大写 `K` → 确认框显示 `Y 确认   N 取消`（面板只显示大写，按键不区分大小写，`Esc` 也可取消）→ 按 `Y` 才真正发送 `SIGTERM(15)`。只发送 SIGTERM（允许进程清理后退出），不提供强杀；除结束进程外不做任何修改。终端宽度 ≥ 110 列时列表显示「端口」列（监听中的 TCP 端口），较窄时可在详情面板中查看。

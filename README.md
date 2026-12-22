# ztop

中文终端进程与资源监控工具（只读），类 top 的中文交互界面：资源总览、趋势图、进程搜索、排序与筛选。

## 安装

**RPM 系（BCLinux / openEuler / CentOS）**

```bash
手动下载
rpm -ivh ztop.rpm
或
curl -fsSL -o /tmp/ztop.rpm https://github.com/Beihuan1770/ztop/releases/download/v0.1.0/ztop-0.1.0-1.x86_64.rpm && rpm -ivh /tmp/ztop.rpm
```

**Debian 系（Ubuntu / Debian）**

```bash
手动下载
apt install ./ztop.deb
或
curl -fsSL -o /tmp/ztop.deb https://github.com/Beihuan1770/ztop/releases/download/v0.1.0/ztop_0.1.0-1_amd64.deb && dpkg -i /tmp/ztop.deb
```

非 root 用户请在命令前加 `sudo`。

卸载：

```bash
rpm -e ztop        # RPM 系
sudo dpkg -r ztop  # Debian 系
```

## 使用

```bash
ztop                 # 打开交互界面
ztop --once          # 输出一帧纯文本快照后退出
ztop --once --top 5  # 快照只显示前 5 个进程
ztop --interval 1s   # 设置刷新间隔（默认 2s，最小 500ms）
ztop --version       # 显示版本号
```

### 快捷键

| 按键 | 作用 |
|:--|:--|
| `/` | 搜索进程（命令 / 用户 / PID，输入即过滤） |
| `c` | 按 CPU 占用排序 |
| `m` | 按内存占用排序 |
| `i` | 按 PID 排序 |
| `f` | 筛选：全部 → 高占用 → 僵尸进程 |
| `↑` / `↓`（或 `k` / `j`） | 选择进程 |
| `PgUp` / `PgDn` | 翻页 |
| `g` / `G` | 跳到顶部 / 底部 |
| `Esc` | 清空搜索 |
| `r` | 立即刷新 |
| `?` | 帮助 |
| `q` | 退出 |

只读模式：不会结束或修改任何进程。

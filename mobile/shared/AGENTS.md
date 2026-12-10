# 两端共用的 WebView 脚本

- `web/channel-link.js`、`web/mobile-ui.js`、`web/mobile-clipboard.js` 和 `web/mobile-system-bars.js` 是原生壳页面脚本的唯一源，目前只有 iOS 加载：`channel-link.js` 拼在 UI 脚本前注入，之后依次是剪贴板、系统区域颜色。不要在平台代码生成或复制同一份脚本。
- 脚本只补充手机原生壳的页面适配；共享聊天功能与布局仍在根目录 `web/`。
- 保留 token 占位符、剪贴板真实点击/单次消费与主框架保护。原生权限和 origin 校验留在各平台原生桥，不能靠页面自行声明可信。
- 新增或重命名资源必须同时更新 Xcode 主目标资源清单（`BridgePreview.xcodeproj/project.pbxproj`）和 `scripts/build-mobile-ios.py` 的资源列表，并运行 `make build-ios`。

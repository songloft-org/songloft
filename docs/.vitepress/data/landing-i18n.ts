// 落地页固定文案的中英字典。Landing.vue 按当前 lang 取值，缺失回退中文。
import type { Lang } from './downloads'

export type Dict = Record<string, string>

const zh: Dict = {
  // Hero
  'hero.badge': '自托管 · 开源 · 零用户追踪',
  'hero.title': '你的音乐，你的服务器',
  'hero.subtitle':
    'Songloft 是面向个人的自托管音乐服务器：数据完全自主、插件化扩展、跨平台客户端，仅管理你合法拥有的音乐。',
  'hero.cta.primary': '快速开始',
  'hero.cta.secondary': '选择安装方式',
  'hero.cta.github': 'GitHub',
  'hero.image': 'Songloft Lynx Web 首页',
  'hero.note': '默认账号 admin / admin，仅供本地测试；对外部署请先设置强密码。',

  // Trust bar
  'trust.title': '一处部署，处处可听',

  // Features section
  'features.eyebrow': '核心能力',
  'features.title': '为「拥有」而生的音乐体验',
  'features.subtitle': '轻量高效的 Go 后端，配合精致的跨平台客户端。',

  // Screenshots gallery
  'gallery.eyebrow': '界面一览',
  'gallery.title': '每一屏都清爽好用',
  'gallery.subtitle': 'Lynx Web 界面实拍，覆盖桌面、平板、手机及亮暗主题。',
  'gallery.playlists': 'Lynx Web 歌单列表',
  'gallery.settings': 'Lynx Web 设置',
  'gallery.library': 'Lynx Web 歌曲库',
  'gallery.link': '查看全部界面截图',

  // Installer
  'install.eyebrow': '开始使用',
  'install.title': '选择你的安装方式',
  'install.subtitle': '二进制、Docker、Bundle、客户端与大屏，总有一款适合你。',
  'install.security': '安全提示：默认 admin / admin 仅限本地测试。任何对外暴露的部署请通过 ADMIN_USERNAME / ADMIN_PASSWORD 设置强密码。',
  'install.edition': '版本',
  'install.platform': '平台',
  'install.download': '下载',
  'install.downloadStable': '下载最新正式版',
  'install.downloadDev': '下载 dev',
  'install.copy': '复制',
  'install.copied': '已复制',
  'install.open': '打开',
  'install.docsHint': '需要更详细的步骤？查看',
  'install.docsLink': '快速开始文档',
  'install.aiTitle': '让 AI 帮我安装',
  'install.aiCopy': '复制安装指令',
  'install.aiGuide': '看小白教程',
  'install.aiPrompt': '请按 Songloft 官方安装指南 https://songloft.hanxi.cc/ai-install 一步步帮我安装 Songloft，先问我装在哪台设备，经我授权后能代办就代办、需要我操作就告诉我点哪里，装好后再问我要不要装插件或下载客户端。',
  'install.copyFailed': '请选中下方文字手动复制',

  // Plugins
  'plugins.eyebrow': '插件生态',
  'plugins.title': '用插件把边界推得更远',
  'plugins.subtitle':
    '基于 QuickJS 沙箱运行的 JS 插件，可扩展音源、元数据、设备控制等能力；权限模型、热更新与健康检查全自动。',
  'plugins.cta.list': '浏览插件合集',
  'plugins.cta.dev': '插件开发指南',
  'plugins.cta.registry': '插件源制作',

  // Third-party clients
  'thirdparty.eyebrow': '社区生态',
  'thirdparty.title': '第三方客户端',
  'thirdparty.subtitle':
    '以下第三方客户端由社区开发者独立维护，已适配 Songloft 服务端，为你提供更多平台选择。',

  // Compliance
  'compliance.title': '合规与版权',
  'compliance.intro': 'Songloft 是帮助你管理自己合法拥有音乐的工具，请在使用前了解：',
  'compliance.i1': '不内置、不分发任何受版权保护的音乐内容',
  'compliance.i2': '请仅管理你合法拥有的音乐（购买 / 自录 / 公有领域 / CC 授权等）',
  'compliance.i3': '第三方插件由社区维护，音源版权责任由使用者自负',
  'compliance.i4': '仅供个人非商业使用，不采集任何用户数据',
  'compliance.more': '详见',
  'compliance.notice': 'NOTICE',
  'compliance.privacy': '隐私说明',

  // Free / anti-scam notice
  'notice.badge': '💚 纯为爱发电',
  'notice.title': '永久免费 · 谨防诈骗',
  'notice.intro': 'Songloft 是完全免费的开源项目，纯粹出于兴趣与热爱开发，与任何商业利益无关。',
  'notice.i1': '✅ 永久免费：没有任何收费功能、内购或会员',
  'notice.i2': '✅ 无广告：不含任何广告或商业推广',
  'notice.i3': '✅ 不接受赞助 / 捐款：官方不设任何收款渠道',
  'notice.i4': '⚠️ 谨防诈骗：任何以 Songloft 名义收费、售卖、代部署收费或索要赞助的行为，都与本项目无关',
  'notice.channel': '官方渠道仅有 GitHub 仓库、文档站、官方微信群、Telegram 群与 Telegram 频道；即便在群内，我们也从不向任何人收取任何费用。请勿上当受骗。',
  'notice.github': 'GitHub 仓库',
  'notice.docs': '文档站',
  'notice.wechat': '官方微信群',
  'notice.telegramGroup': 'Telegram 群',
  'notice.telegramChannel': 'Telegram 频道',

  // Final CTA
  'cta.title': '准备好拥有自己的音乐服务器了吗？',
  'cta.subtitle': '几分钟即可跑起来，数据始终在你手中。',
  'cta.primary': '立即开始',
  'cta.github': '在 GitHub 上 Star',
}

const en: Dict = {
  'hero.badge': 'Self-hosted · Open source · No user tracking',
  'hero.title': 'Your music, your server',
  'hero.subtitle':
    'Songloft is a self-hosted music server for individuals: fully own your data, extend with plugins, play everywhere — for music you legally own.',
  'hero.cta.primary': 'Get started',
  'hero.cta.secondary': 'Choose install',
  'hero.cta.github': 'GitHub',
  'hero.image': 'Songloft Lynx Web home screen',
  'hero.note': 'Default admin / admin is for local testing only — set a strong password before exposing it.',

  'trust.title': 'Deploy once, listen everywhere',

  'features.eyebrow': 'Core features',
  'features.title': 'A music experience built around ownership',
  'features.subtitle': 'A lightweight Go backend paired with polished cross-platform clients.',

  'gallery.eyebrow': 'Interface',
  'gallery.title': 'Clean and usable on every screen',
  'gallery.subtitle': 'Lynx Web screenshots on desktop, tablet, and phone in light and dark themes.',
  'gallery.playlists': 'Lynx Web playlists',
  'gallery.settings': 'Lynx Web settings',
  'gallery.library': 'Lynx Web music library',
  'gallery.link': 'View all screenshots',

  'install.eyebrow': 'Get started',
  'install.title': 'Choose how to install',
  'install.subtitle': 'Binary, Docker, Bundle, clients and big screens — there is one for you.',
  'install.security': 'Security: default admin / admin is local-only. For any exposed deployment, set a strong ADMIN_USERNAME / ADMIN_PASSWORD.',
  'install.edition': 'Edition',
  'install.platform': 'Platform',
  'install.download': 'Download',
  'install.downloadStable': 'Latest stable',
  'install.downloadDev': 'Download dev',
  'install.copy': 'Copy',
  'install.copied': 'Copied',
  'install.open': 'Open',
  'install.docsHint': 'Need step-by-step details? See the',
  'install.docsLink': 'Quick Start docs',
  'install.aiTitle': 'Install with an AI assistant',
  'install.aiCopy': 'Copy installation prompt',
  'install.aiGuide': 'Read the beginner’s guide',
  'install.aiPrompt': 'Please follow the official Songloft guide at https://songloft.hanxi.cc/en/ai-install to help me install Songloft step by step, starting by asking which device to use, doing what I authorize or telling me what to click, then asking if I want plugins or client downloads.',
  'install.copyFailed': 'Select the text below to copy it manually',

  'plugins.eyebrow': 'Plugin ecosystem',
  'plugins.title': 'Push the limits with plugins',
  'plugins.subtitle':
    'JS plugins run in a QuickJS sandbox to add audio sources, metadata and device control — permissions, hot-reload and health checks all automatic.',
  'plugins.cta.list': 'Browse plugins',
  'plugins.cta.dev': 'Plugin dev guide',
  'plugins.cta.registry': 'Build a registry',

  'thirdparty.eyebrow': 'Community',
  'thirdparty.title': 'Third-party clients',
  'thirdparty.subtitle':
    'These third-party clients are independently maintained by community developers and support connecting to Songloft servers.',

  'compliance.title': 'Compliance & copyright',
  'compliance.intro': 'Songloft helps you manage music you legally own. Before using it, please note:',
  'compliance.i1': 'It ships and distributes no copyrighted music content',
  'compliance.i2': 'Manage only music you legally own (purchased / self-recorded / public domain / CC)',
  'compliance.i3': 'Third-party plugins are community-maintained; source copyright is the user’s responsibility',
  'compliance.i4': 'For personal, non-commercial use; no user data is collected',
  'compliance.more': 'See',
  'compliance.notice': 'NOTICE',
  'compliance.privacy': 'Privacy',

  'notice.badge': '💚 A labor of love',
  'notice.title': 'Free forever · Beware of scams',
  'notice.intro': 'Songloft is a fully free, open-source project built purely out of passion — with no commercial interest whatsoever.',
  'notice.i1': '✅ Free forever: no paid features, in-app purchases, or subscriptions',
  'notice.i2': '✅ No ads: no advertising or commercial promotion of any kind',
  'notice.i3': '✅ No sponsorship / donations: there is no payment channel at all',
  'notice.i4': '⚠️ Beware of scams: anyone charging fees, selling copies, offering paid deployment, or soliciting donations in Songloft’s name is unrelated to this project',
  'notice.channel': 'The only official channels are the GitHub repository, the docs site, the official WeChat group, the Telegram group, and the Telegram channel; we never charge anyone, not even inside the group. Please stay alert to scams.',
  'notice.github': 'GitHub repo',
  'notice.docs': 'Docs site',
  'notice.wechat': 'WeChat group',
  'notice.telegramGroup': 'Telegram group',
  'notice.telegramChannel': 'Telegram channel',

  'cta.title': 'Ready to own your music server?',
  'cta.subtitle': 'Up and running in minutes — your data stays with you.',
  'cta.primary': 'Start now',
  'cta.github': 'Star on GitHub',
}

export const MESSAGES: Record<Lang, Dict> = { zh, en }

export function createT(lang: Lang) {
  const dict = MESSAGES[lang] ?? zh
  return (key: string): string => dict[key] ?? zh[key] ?? key
}

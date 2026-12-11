const zh = {
  name: '袖蝶', computers: '我的电脑', settings: '设置', back: '返回', add: '添加电脑',
  slogan: '在一个工作台里，和不同的 Agent 一起做项目。',
  chats: '会话', tasks: '任务', pending: '待处理', history: '会话历史', notPaired: '未连接电脑', navigation: '主导航',
  httpsServiceRequired: '此记录缺少 HTTPS 服务地址。请在电脑连接远程服务后，重新扫码配对。',
  empty: '连接你的电脑', emptyHelp: '在电脑上打开「远程访问」，为此手机生成配对链接。',
  manage: '管理电脑', view: '仅查看', operate: '可操作', lastSeen: '上次连接',
  pairTitle: '配对电脑', pairHelp: '扫描电脑「远程访问」中的二维码，或粘贴配对链接。',
  webPairHelp: '在电脑的「远程访问」中添加设备，打开网页配对链接，或在此粘贴配对链接。',
  webCameraPairHelp: '在电脑的「远程访问」中添加设备，扫描二维码或粘贴配对链接。',
  webForgetHelp: '此浏览器会删除该电脑的配对记录。若要撤销授权，请在电脑的「远程访问」中移除此设备。',
  scanButton: '扫描二维码', scanning: '正在扫描…', paste: '粘贴', link: '配对链接',
  cameraPermission: '请允许浏览器使用相机。', cameraAim: '将电脑上的配对二维码对准取景框。',
  cameraInvalid: '请扫描当前服务的袖蝶配对二维码。', cameraBack: '返回配对页',
  pairButton: '开始配对', connecting: '正在连接…', waiting: '正在等待电脑响应…',
  codeTitle: '输入配对码', codeHelp: '输入电脑「远程访问」中显示的六位数字。',
  codeSubmit: '验证配对码', codeSubmitting: '正在验证…', codeVerified: '配对码已验证，请在电脑上授权。',
  codeIncorrect: '配对码不正确，还可尝试 {count} 次。',
  cancel: '取消', canceling: '正在取消…',
  initializing: '正在读取本机设置…', retry: '重试', tryConnection: '重新连接',
  offline: '离线', offlineCache: '显示本机缓存',
  lock: 'App 锁', lockHelp: '打开 App 或从后台返回时，需要验证身份才能查看数据。',
  locked: 'App 已锁定', unlockButton: '解锁', authenticating: '正在验证…',
  language: '语言', system: '跟随系统', forget: '忘记', forgetTitle: '忘记这台电脑？',
  theme: '主题', themeSystem: '跟随系统', themeLight: '浅色', themeDark: '深色',
  updateTitle: '应用更新', updateVersion: '当前版本', updateCheck: '检查更新', updateChecking: '正在检查更新…',
  updateCurrent: '没有可用更新。', updateAvailable: '{version} 版本可用', dismiss: '关闭',
  updateDownload: '下载', updateDownloading: '正在下载并校验更新…', updateVerified: '已下载并通过校验。', updateInstall: '打开安装程序',
  updateOpening: '正在打开 Android 安装程序…',
  updateCheckFailed: '无法检查更新。请检查网络后重试。', updateUnverified: '更新缺少有效的校验信息，无法下载。',
  updateDownloadFailed: '下载或校验失败，请重试。', updateInstallFailed: '无法打开 Android 安装程序，请重试。',
  updateDownloadAgain: '本机安装包已失效，请重新下载。', updateIncompatible: '此安装包不能升级当前应用。',
  updateInstallPermission: '请在 Android 设置中允许袖蝶安装应用，然后返回并再次打开安装程序。',
  forgetHelp: '此手机会删除该电脑的配对记录和本机缓存。若要撤销授权，请在电脑的「远程访问」中移除此设备。',
  migrated: '已导入旧版设备设置。', migrationRepair: '无法读取旧版设备密钥，请重新配对。',
  imageChoice: '添加图片', gallery: '从相册选择', camera: '拍摄照片', imageInvalid: '不支持此图片格式，或图片超过 4 MiB。',
  imageExpired: '连接已切换，未使用这张图片。', clipboardError: '无法读取剪贴板。请在输入框内长按粘贴。',
  initialize: '无法读取本机设置。', invalidLink: '这不是有效的 Helico 配对链接。',
  pair: '配对未完成。请确认电脑在线、链接未过期，并在电脑上批准。',
  pairDenied: '电脑拒绝了配对。请在电脑上生成新的配对链接。', pairExpired: '配对链接已过期，请在电脑上生成新链接。',
  pairCodeExhausted: '配对码尝试次数已用完，请在电脑上生成新链接。',
  pairUpgradeRequired: '当前版本不支持输入配对码。请更新桌面端或客户端后重试。',
  pairCodeUnavailable: '配对码未能提交，请重新配对。',
  scan: '无法扫描。请检查相机权限，或改用配对链接。', unlock: '验证失败，请重试。', lockFailed: '无法更改 App 锁，请检查系统身份验证设置。',
  forgetFailed: '无法删除本机配对记录，请重试。', revoked: '这台电脑已撤销此手机的访问权，请重新配对。'
}

const en: typeof zh = {
  name: 'Helico', computers: 'My computers', settings: 'Settings', back: 'Back', add: 'Add computer',
  slogan: 'Work on projects with different agents in one workspace.',
  chats: 'Chats', tasks: 'Tasks', pending: 'Needs you', history: 'Chat history', notPaired: 'No computer connected', navigation: 'Main navigation',
  httpsServiceRequired: 'This computer has no HTTPS service address. Connect it to the service, then scan a new pairing code.',
  empty: 'Connect a computer', emptyHelp: 'Open Remote Access on your computer and create a pairing link for this phone.',
  manage: 'Manage computers', view: 'View only', operate: 'Can operate', lastSeen: 'Last connected',
  pairTitle: 'Pair a computer', pairHelp: 'Scan the QR code in Remote Access on your computer, or paste the pairing link.',
  webPairHelp: 'Add a device in Remote Access on your computer. Open the web pairing link or paste a pairing link here.',
  webCameraPairHelp: 'Add a device in Remote Access on your computer, then scan the QR code or paste the pairing link.',
  webForgetHelp: 'This browser will erase the pairing. To revoke access, remove this device under Remote Access on your computer.',
  scanButton: 'Scan QR code', scanning: 'Scanning…', paste: 'Paste', link: 'Pairing link',
  cameraPermission: 'Allow the browser to use your camera.', cameraAim: 'Center the pairing QR code from your computer in the frame.',
  cameraInvalid: 'Scan a Helico pairing QR code for this service.', cameraBack: 'Back to pairing',
  pairButton: 'Start pairing', connecting: 'Connecting…', waiting: 'Waiting for your computer…',
  codeTitle: 'Enter the pairing code', codeHelp: 'Enter the six digits shown in Remote Access on your computer.',
  codeSubmit: 'Verify code', codeSubmitting: 'Verifying…', codeVerified: 'Code verified. Approve the pairing on your computer.',
  codeIncorrect: 'Incorrect code. Attempts left: {count}.',
  cancel: 'Cancel', canceling: 'Cancelling…',
  initializing: 'Reading device settings…', retry: 'Retry', tryConnection: 'Reconnect',
  offline: 'Offline', offlineCache: 'Showing saved data',
  lock: 'App Lock', lockHelp: 'Authenticate to see data when you open the app or return to it.',
  locked: 'App locked', unlockButton: 'Unlock', authenticating: 'Authenticating…',
  language: 'Language', system: 'System language', forget: 'Forget', forgetTitle: 'Forget this computer?',
  theme: 'Theme', themeSystem: 'Follow system', themeLight: 'Light', themeDark: 'Dark',
  updateTitle: 'App updates', updateVersion: 'Current version', updateCheck: 'Check for updates', updateChecking: 'Checking for updates…',
  updateCurrent: 'No update available.', updateAvailable: 'Version {version} available', dismiss: 'Dismiss',
  updateDownload: 'Download', updateDownloading: 'Downloading and verifying the update…', updateVerified: 'Downloaded and verified.', updateInstall: 'Open installer',
  updateOpening: 'Opening the Android installer…',
  updateCheckFailed: 'Could not check for updates. Check your connection and try again.', updateUnverified: 'The update has no valid checksum and cannot be downloaded.',
  updateDownloadFailed: 'Could not download or verify the update. Try again.', updateInstallFailed: 'Could not open the Android installer. Try again.',
  updateDownloadAgain: 'The downloaded update is no longer valid. Download it again.', updateIncompatible: 'This package cannot update the installed app.',
  updateInstallPermission: 'Allow Helico to install apps in Android settings, then return and tap Open installer again.',
  forgetHelp: 'This phone will erase the pairing and its saved data. To revoke access, remove this device under Remote Access on your computer.',
  migrated: 'Device settings imported from the previous app.', migrationRepair: 'The old device key could not be read. Pair again to reconnect.',
  imageChoice: 'Add an image', gallery: 'Choose from photos', camera: 'Take a photo', imageInvalid: 'Unsupported image format, or the image exceeds 4 MiB.',
  imageExpired: 'The connection changed. The image was not used.', clipboardError: 'Could not read the clipboard. Press and hold in the field to paste.',
  initialize: 'Could not read device settings.', invalidLink: 'This is not a valid Helico pairing link.',
  pair: 'Pairing did not finish. Check that your computer is online, the link is valid, and the computer approves the request.',
  pairDenied: 'The computer denied pairing. Create a new pairing link on the computer.', pairExpired: 'The pairing link expired. Create a new link on the computer.',
  pairCodeExhausted: 'No code attempts left. Create a new pairing link on your computer.',
  pairUpgradeRequired: 'This version cannot handle code entry. Update your desktop or client and try again.',
  pairCodeUnavailable: 'The code could not be sent. Start pairing again.',
  scan: 'Could not scan. Check camera permissions or paste a pairing link.', unlock: 'Authentication failed. Please try again.', lockFailed: 'Could not change App Lock. Check your device authentication settings.',
  forgetFailed: 'Could not remove the pairing from this phone. Try again.', revoked: 'This computer has revoked access for this phone. Pair again to reconnect.'
}

export type Language = 'system' | 'zh-CN' | 'en'

export function getLocale(language: Language) {
  if (language !== 'system') return language
  return navigator.language.toLowerCase().startsWith('zh') ? 'zh-CN' : 'en'
}

export function getLanguage(): Language {
  try {
    const saved = localStorage.getItem('helico:mobile-language')
    if (saved === 'zh-CN' || saved === 'en') return saved
  } catch { return 'system' }
  return 'system'
}

export const strings = { 'zh-CN': zh, en }
export type Strings = typeof zh

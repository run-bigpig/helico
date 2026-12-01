import { installDesktopBridge } from './platform/wails/bridge'

await installDesktopBridge()
await import('./main')

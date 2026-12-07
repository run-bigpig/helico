import { installDesktopBridge } from './platform/wails/bridge'

await installDesktopBridge()
if (location.hash === '#desktop-pet') await import('./desktop-pet-window')
else await import('./main')

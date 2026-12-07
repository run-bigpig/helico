import { StrictMode } from 'react'
import { createRoot } from 'react-dom/client'
import { DesktopPet } from './components/DesktopPet'
import { startCoreConnection } from './core-store'
import { startUiLanguage } from './language'
import { followPreferences } from './preferences'

document.documentElement.dataset.window = 'desktop-pet'
startUiLanguage()
followPreferences()
startCoreConnection('pets')

const root = document.getElementById('root')
if (!root) throw new Error('missing #root')
createRoot(root).render(<StrictMode><DesktopPet /></StrictMode>)

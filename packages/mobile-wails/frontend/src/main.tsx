import { createRoot } from 'react-dom/client'
import '@helico/remote-client/styles.css'
import '@helico/remote-client/inbox.css'
import './mobile.css'
import { App } from './App'
import { createMobileSession } from './session'

const root = createRoot(document.getElementById('root')!)

if (import.meta.env.MODE === 'web') {
  void import('./web/entry').then(({ renderWeb }) => renderWeb(root))
} else {
  void import('./wails').then(({ native }) => root.render(<App session={createMobileSession(native)} native={native} />))
}

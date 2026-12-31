import { createRoot } from 'react-dom/client'
import { HashRouter } from 'react-router'
import { AgendaDemo } from './features/agenda/agenda-demo'
import { AgendaSession } from './features/agenda/agenda-session'
import './features/agenda/demo.css'

createRoot(document.getElementById('app')!).render(
  <HashRouter>
    {import.meta.env.VITE_AUTH_REAL === 'true' ? <AgendaSession /> : <AgendaDemo />}
  </HashRouter>,
)

import '@xyflow/react/dist/style.css'
import './styles.css'
import { StrictMode } from 'react'
import { createRoot } from 'react-dom/client'
import { httpSource, type Source } from './api'
import App from './App'

const mock = new URLSearchParams(location.search).get('mock') === '1'
const load: Promise<Source> = mock ? import('./mock').then((m) => m.mockSource) : Promise.resolve(httpSource)

void load.then((source) =>
  createRoot(document.getElementById('root')!).render(
    <StrictMode>
      <App source={source} />
    </StrictMode>,
  ),
)

// Builds the website and starts the exchange: node run.mjs
// Anything after that is passed to the server, for example: node run.mjs -bots=false
import { spawnSync } from 'node:child_process'
import { existsSync } from 'node:fs'
import path from 'node:path'

const root = import.meta.dirname
const web = path.join(root, 'web')

function run(command, folder) {
  const r = spawnSync(command, { cwd: folder, stdio: 'inherit', shell: true })
  if (r.status !== 0) process.exit(r.status ?? 1)
}

if (spawnSync('go version', { shell: true }).status !== 0) {
  console.error('Go is not installed, or this terminal was opened before it was. See https://go.dev/dl/')
  process.exit(1)
}
if (!existsSync(path.join(web, 'node_modules'))) run('npm ci --no-fund --no-audit', web)
run('npm run build', web)
const name = path.join('bin', process.platform === 'win32' ? 'exchange.exe' : 'exchange')
run(`go build -o ${name} ./cmd/exchange`, root)

// Ctrl+C reaches the server directly. It saves everything and stops, and only
// then does this script end.
process.on('SIGINT', () => {})
const server = spawnSync(path.join(root, name), process.argv.slice(2), { cwd: root, stdio: 'inherit' })
process.exit(server.status ?? 0)

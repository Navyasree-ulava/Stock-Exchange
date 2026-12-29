import { execFileSync } from 'node:child_process'
import { existsSync } from 'node:fs'
import path from 'node:path'
import { binary, root } from './server'

/** Builds the server with the current website inside it. */
export default function build() {
  if (!existsSync(path.join(root, 'web/dist/index.html'))) throw new Error('Run "npm run build" first.')
  execFileSync('go', ['build', '-o', binary, './cmd/exchange'], { cwd: root, stdio: 'inherit' })
}

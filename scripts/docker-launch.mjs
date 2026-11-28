// Compose tasks own container startup and shutdown. This debug session follows
// logs; VS Code's postDebugTask also runs on forced debugger termination.
import { execFile, spawn } from 'node:child_process';
import { promisify } from 'node:util';
import { setTimeout as delay } from 'node:timers/promises';

const args = ['compose', '--project-name', 'sonos-airplay-vscode', '-f', 'compose.web.yaml', '-f', 'compose.vscode.yaml'];
const url = 'http://127.0.0.1:18080';
const docker = promisify(execFile);
try {
  const { stdout } = await docker('docker', [...args, 'ps', '--all', '--quiet', 'bridge'], { windowsHide: true, timeout: 10000 });
  const id = stdout.trim();
  if (!/^[a-f0-9]{12,64}$/.test(id)) throw new Error('Docker bridge container was not found. Run the Docker web UI start task.');
  const { stdout: configuration } = await docker('docker', ['inspect', '--format', '{{json .HostConfig}}', id], { windowsHide: true, timeout: 10000 });
  const host = JSON.parse(configuration);
  const published = host.PortBindings?.['18080/tcp']?.some(port => port.HostIp === '127.0.0.1' && port.HostPort === '18080');
  if (host.NetworkMode === 'host' || !published) {
    throw new Error('Port 18080 is not published to Windows. Restart using Docker: Sonos web UI (Desktop preview), which includes compose.vscode.yaml.');
  }
  let reachable = false;
  for (let attempt = 0; attempt < 5; attempt++) {
    try {
      const response = await fetch(`${url}/healthz`, { signal: AbortSignal.timeout(1500), redirect: 'error' });
      if (response.ok && (await response.json()).live === true) { reachable = true; break; }
    } catch { /* Allow a short delay for Docker's published-port listener. */ }
    if (attempt < 4) await delay(500);
  }
  if (!reachable) throw new Error(`Docker is running but Windows cannot reach ${url}. Check the published port and Docker Desktop networking.`);
} catch (error) {
  console.error(`Docker web UI startup failed: ${error.message}`);
  process.exit(1);
}
console.log(`Bridge web UI: ${url}`);
if (process.argv.includes('--check')) process.exit(0);
console.log('Stop debugging to stop this Docker bridge. Saved room selections are retained.');
console.log('This Docker Desktop launch previews the UI. For LAN discovery and reception on Windows, use Windows: Sonos web UI (LAN).');
const child = spawn('docker', [...args, 'logs', '--follow', '--no-color', 'bridge'], {
  stdio: 'inherit', windowsHide: true,
});
let stopping = false;
child.on('error', error => { console.error(error.message); process.exitCode = 1; });
child.on('exit', code => { if (!stopping) process.exitCode = code ?? 1; });
function stop() {
  stopping = true;
  child.kill();
}
process.on('SIGINT', stop);
process.on('SIGTERM', stop);

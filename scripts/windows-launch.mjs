// Use VS Code's built-in JavaScript debugger to launch the supervised Linux runtime.
// No npm dependencies or native Windows receiver binaries are required.
import { spawn } from 'node:child_process';
import { fileURLToPath } from 'node:url';
import { randomBytes } from 'node:crypto';

const script = fileURLToPath(new URL('./windows.ps1', import.meta.url));
const args = ['-NoLogo', '-NoProfile', '-ExecutionPolicy', 'Bypass', '-File', script];
let stopping = false;
const token = randomBytes(16).toString('hex');
const config = process.env.BRIDGE_CONFIG ? ['-Config', process.env.BRIDGE_CONFIG] : [];
const web = process.argv.includes('--web');
let refreshTimer;
let refreshChild;
let outputTail = '';
const child = spawn('powershell.exe', [...args, '-Action', web ? 'Web' : 'Run', '-OwnerPID', String(process.pid), '-LaunchToken', token, ...config], { stdio: web ? ['inherit', 'pipe', 'pipe'] : 'inherit', windowsHide: true });
if (web) {
  child.stderr.on('data', data => process.stderr.write(data));
  child.stdout.on('data', data => {
    process.stdout.write(data);
    outputTail = (outputTail + data.toString()).slice(-2048);
    if (!refreshTimer && !stopping && outputTail.includes('Windows web UI: http://127.0.0.1:18080')) {
      refreshTimer = setInterval(() => {
        if (stopping || refreshChild) return;
        refreshChild = spawn('powershell.exe', [...args, '-Action', 'RefreshWebDiscovery'], { stdio: ['ignore', 'ignore', 'inherit'], windowsHide: true });
        refreshChild.on('error', error => console.error(`Discovery refresh failed: ${error.message}`));
        refreshChild.on('close', code => {
          refreshChild = undefined;
          if (code !== 0 && !stopping) console.error('Native discovery refresh failed; previous speaker hints are retained.');
        });
      }, 60000);
    }
  });
}
function stopRefresh() {
  clearInterval(refreshTimer);
  refreshChild?.kill();
}
child.on('error', error => { console.error(error.message); process.exitCode = 1; });
child.on('exit', code => { stopRefresh(); if (!stopping) process.exitCode = code ?? 1; });
function stop() {
  if (stopping) return;
  stopping = true;
  stopRefresh();
  const cleanup = spawn('powershell.exe', [...args, '-Action', 'Stop', '-LaunchToken', token], { stdio: 'inherit', windowsHide: true });
  cleanup.on('error', error => { console.error(error.message); process.exit(1); });
  cleanup.on('exit', code => { child.kill(); process.exit(code ?? 1); });
}
process.on('SIGINT', stop);
process.on('SIGTERM', stop);
// VS Code's postDebugTask also calls Stop, including on forced debugger termination.

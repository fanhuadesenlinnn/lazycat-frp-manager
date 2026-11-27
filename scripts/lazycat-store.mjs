// Uses the pinned official LazyCat CLI; credentials are supplied only through Secrets.
import fs from 'node:fs';
import path from 'node:path';
import { createRequire } from 'node:module';
import { pathToFileURL } from 'node:url';
import { spawnSync } from 'node:child_process';

function resolveCliRoot() {
  const candidates = [
    process.env.LZC_CLI_ROOT,
    '.tools/node_modules/@lazycatcloud/lzc-cli',
    '../.build-tools/node_modules/@lazycatcloud/lzc-cli',
    '.build-tools/node_modules/@lazycatcloud/lzc-cli',
  ].filter(Boolean);
  for (const candidate of candidates) {
    const resolved = path.resolve(candidate);
    if (fs.existsSync(path.join(resolved, 'package.json'))) return resolved;
  }
  throw new Error(
    '未找到 lzc-cli：请先 npm install --prefix .tools @lazycatcloud/lzc-cli@2.0.9，或用 LZC_CLI_ROOT 指定安装目录',
  );
}

const cliRoot = resolveCliRoot();
const requireCLI = createRequire(path.join(cliRoot, 'package.json'));
const yaml = requireCLI('js-yaml');
const logger = requireCLI('loglevel');
logger.setLevel('info');
const cli = path.join(cliRoot, 'scripts/cli.js');
const load = (file) => import(pathToFileURL(path.join(cliRoot, 'lib', file)).href);

function setManifestImage(ref) {
  const lines = fs.readFileSync('lzc-manifest.yml', 'utf8').split(/\r?\n/);
  let patched = 0;
  const out = lines.map((line) => {
    if (/^\s*image:/.test(line)) {
      patched += 1;
      return line.replace(/^(\s*)image:.*$/, `$1image: ${ref}`);
    }
    return line;
  });
  if (patched !== 2) throw new Error('lzc-manifest.yml 必须同时包含 gateway 和 client 两个 image 引用');
  const next = out.join('\n');
  const parsed = yaml.load(next);
  if (
    parsed?.application?.image !== ref ||
    parsed?.services?.client?.image !== ref ||
    parsed?.services?.client?.network_mode !== 'host'
  ) {
    throw new Error('manifest 镜像或 Host 网络配置无效');
  }
  fs.writeFileSync('lzc-manifest.yml', next);
}

function runCLI(args, capture = false) {
  const result = spawnSync(process.execPath, [cli, ...args], {
    env: process.env,
    encoding: 'utf8',
    timeout: 20 * 60 * 1000,
    maxBuffer: 2 * 1024 * 1024,
    stdio: capture ? ['ignore', 'pipe', 'pipe'] : ['ignore', 'inherit', 'inherit'],
  });
  if (result.error || result.status !== 0) {
    throw new Error(`Lazycat CLI failed: ${args[0]} ${args[1] || ''}`);
  }
  return result.stdout || '';
}

async function login() {
  const username = (process.env.LAZYCAT_USERNAME || '').trim();
  let password = process.env.LAZYCAT_PASSWORD || '';
  if (!username || !password) throw new Error('Missing LAZYCAT_USERNAME / LAZYCAT_PASSWORD Secrets');
  if (password !== password.trim()) {
    password = password.trim();
  }
  const { default: config } = await load('config/env.js');
  config.save = () => {};
  const { reLogin } = await load('appstore/login.js');
  await reLogin({ username, password });
  const token = String(config.get('token') || '').trim();
  if (!token || /[\r\n]/.test(token)) throw new Error('Login did not return a valid token');
  if (!process.env.GITHUB_ENV) {
    console.log('登录成功（本地自检模式，未写入任何文件）。');
    return;
  }
  console.log(`::add-mask::${token}`);
  fs.appendFileSync(process.env.GITHUB_ENV, `LZC_CLI_TOKEN=${token}\n`, { mode: 0o600 });
}

async function assertLpkReferences(lpkPath, ref) {
  const tar = requireCLI('tar');
  const tmpDir = fs.mkdtempSync(path.join('dist', '.lpk-check-'));
  try {
    await tar.x({
      file: lpkPath,
      cwd: tmpDir,
      filter: (entry) => entry === 'manifest.yml' || entry === 'package.yml',
    });
    const manifestPath = path.join(tmpDir, 'manifest.yml');
    if (!fs.existsSync(manifestPath)) throw new Error('LPK 内缺少 manifest.yml');
    const manifest = yaml.load(fs.readFileSync(manifestPath, 'utf8'));
    if (
      manifest?.application?.image !== ref ||
      manifest?.services?.client?.image !== ref ||
      manifest?.services?.client?.network_mode !== 'host'
    ) {
      throw new Error('LPK 内镜像引用或 Host 网络配置不正确');
    }
    const expectedPackage = yaml.load(fs.readFileSync('package.yml', 'utf8'));
    const packedPackage = yaml.load(fs.readFileSync(path.join(tmpDir, 'package.yml'), 'utf8'));
    if (packedPackage?.package !== expectedPackage.package || packedPackage?.version !== expectedPackage.version) {
      throw new Error('LPK 内应用标识或版本与 package.yml 不一致');
    }
  } finally {
    fs.rmSync(tmpDir, { recursive: true, force: true });
  }
}

async function preparePackage({ archSuffix = true } = {}) {
  if (!process.env.LZC_CLI_TOKEN) throw new Error('Missing LZC_CLI_TOKEN');
  const image = process.env.PUBLIC_IMAGE;
  const arch = process.env.STORE_ARCH || 'amd64';
  if (!/^ghcr\.io\/[a-z0-9_./-]+:[a-z0-9_.-]+$/.test(image || '')) {
    throw new Error('Invalid PUBLIC_IMAGE');
  }
  if (!['amd64', 'arm64'].includes(arch)) throw new Error('Invalid STORE_ARCH');
  fs.mkdirSync('dist', { recursive: true });

  const copied = runCLI(['appstore', 'copy-image', image, '--arch', arch, '--trace-level', 'quiet'], true);
  const refs = copied
    .split(/\r?\n/)
    .map((line) => line.trim())
    .filter((line) => /^registry\.lazycat\.cloud\/[A-Za-z0-9_./-]+:[A-Za-z0-9_.-]+$/.test(line));
  if (refs.length !== 1) throw new Error('copy-image 未返回唯一的懒猫官方镜像地址');
  const ref = refs[0];

  const pkg = yaml.load(fs.readFileSync('package.yml', 'utf8'));
  setManifestImage(ref);
  const lpk = `dist/frp-manager-${pkg.version}${archSuffix ? `-${arch}` : ''}.lpk`;
  runCLI(['project', 'release', '-f', 'lzc-build.yml', '-o', lpk]);
  await assertLpkReferences(lpk, ref);
  runCLI(['lpk', 'lint', lpk]);
  runCLI(['lpk', 'info', lpk]);

  fs.writeFileSync(`dist/IMAGE-${arch}.txt`, `image: ${ref}\nsource: ${image}\narch: ${arch}\n`);
  fs.writeFileSync(`dist/lzc-manifest-${arch}.yml`, fs.readFileSync('lzc-manifest.yml'));
  fs.writeFileSync(
    `dist/package-${arch}.json`,
    JSON.stringify({ package: pkg.package, version: pkg.version, image: ref, sourceImage: image, arch, lpk }, null, 2) + '\n',
  );
  console.log(`Official image (${arch}): ${ref} -> ${lpk}`);
  return { pkg, ref, arch, lpk };
}

try {
  const cmd = process.argv[2];
  if (cmd === 'login' || cmd === 'check') await login();
  else if (cmd === 'package') await preparePackage({ archSuffix: true });
  else throw new Error('Expected login, check, or package');
} catch (error) {
  let message = String(error?.message || 'Lazycat operation failed');
  for (const secret of [process.env.LAZYCAT_USERNAME, process.env.LAZYCAT_PASSWORD, process.env.LZC_CLI_TOKEN]) {
    if (secret) message = message.split(secret).join('***');
  }
  console.error(message);
  process.exitCode = 1;
}

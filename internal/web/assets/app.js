(() => {
  'use strict';

  const state = {
    overview: null,
    selectedId: null,
    editingId: null,
    logs: [],
    logStream: null,
    overviewStream: null,
  };

  const $ = (id) => document.getElementById(id);

  // Theme toggle (auto -> dark -> light)
  function initTheme() {
    const saved = localStorage.getItem('frp_mgr_theme');
    if (saved === 'dark' || saved === 'light') {
      document.documentElement.setAttribute('data-theme', saved);
    }
    $('btnTheme').addEventListener('click', () => {
      const cur = document.documentElement.getAttribute('data-theme');
      const prefersDark = matchMedia('(prefers-color-scheme: dark)').matches;
      const next = cur ? (cur === 'dark' ? 'light' : 'dark') : (prefersDark ? 'light' : 'dark');
      document.documentElement.setAttribute('data-theme', next);
      localStorage.setItem('frp_mgr_theme', next);
    });
  }

  function toast(msg, kind = 'info') {
    const el = document.createElement('div');
    el.className = `toast ${kind}`;
    el.textContent = msg;
    $('toastContainer').appendChild(el);
    setTimeout(() => el.remove(), 3200);
  }

  async function api(method, url, body) {
    const opts = { method, headers: {} };
    if (body !== undefined) {
      opts.headers['Content-Type'] = 'application/json';
      opts.body = JSON.stringify(body);
    }
    const resp = await fetch(url, opts);
    const data = await resp.json().catch(() => ({}));
    if (!resp.ok) throw new Error(data.error || `请求失败 (${resp.status})`);
    return data;
  }

  function formatDuration(startedAt) {
    if (!startedAt || startedAt.startsWith('0001')) return '—';
    const sec = Math.max(0, Math.floor((Date.now() - new Date(startedAt).getTime()) / 1000));
    if (sec < 60) return `${sec} 秒`;
    const min = Math.floor(sec / 60);
    if (min < 60) return `${min} 分 ${sec % 60} 秒`;
    const hr = Math.floor(min / 60);
    if (hr < 24) return `${hr} 小时 ${min % 60} 分`;
    return `${Math.floor(hr / 24)} 天 ${hr % 24} 小时`;
  }

  function connDotClass(view) {
    const st = view.status.state;
    if (st === 'running') {
      if (view.status.runtime?.fresh && view.status.runtime?.rpc_registered) return 'dot-ok';
      return 'dot-warn';
    }
    if (st === 'backoff' || st === 'starting') return 'dot-warn';
    if (view.status.last_error) return 'dot-err';
    return 'dot-muted';
  }

  function stateLabel(st) {
    const map = {
      running: ['运行中', 'badge-ok'],
      starting: ['启动中', 'badge-warn'],
      backoff: ['断线重连中', 'badge-warn'],
      stopping: ['停止中', 'badge-warn'],
      stopped: ['已停止', ''],
    };
    return map[st] || [st, ''];
  }

  function renderOverview(data) {
    state.overview = data;
    $('appVersion').textContent = `LazyCat · v${data.version}`;
    $('kpiRunning').textContent = data.summary.running_connections;
    $('kpiTotal').textContent = data.summary.total_connections;
    $('kpiTunnelsRunning').textContent = data.summary.running_tunnels;
    $('kpiTunnelsTotal').textContent = data.summary.total_tunnels;
    $('kpiHeals').textContent = data.summary.watchdog_heals;
    $('kpiBinState').textContent = data.client_bin_ready ? '✅ 已就绪' : '⚠️ 未找到内核';
    $('connCountBadge').textContent = data.connections.length;

    const listEl = $('connList');
    if (data.connections.length === 0) {
      listEl.innerHTML = '<div class="empty-mini">暂无连接，点击上方新建</div>';
      state.selectedId = null;
      closeLogStream();
      $('emptyState').classList.remove('hidden');
      $('detailView').classList.add('hidden');
      return;
    }

    if (!state.selectedId || !data.connections.some((c) => c.config.id === state.selectedId)) {
      state.selectedId = data.connections[0].config.id;
      connectLogStream(state.selectedId);
    }

    listEl.innerHTML = '';
    for (const view of data.connections) {
      const btn = document.createElement('button');
      btn.className = `conn-item ${view.config.id === state.selectedId ? 'active' : ''}`;
      btn.innerHTML = `
        <div class="conn-item-left">
          <span class="dot ${connDotClass(view)}"></span>
          <div style="min-width:0">
            <div class="conn-item-name"></div>
            <div class="conn-item-sub mono"></div>
          </div>
        </div>
        <span class="conn-item-badge">${view.status.runtime?.running || 0}/${view.status.runtime?.total || 0}</span>
      `;
      btn.querySelector('.conn-item-name').textContent = view.config.name;
      btn.querySelector('.conn-item-sub').textContent = view.config.client_id || '未配置 ID';
      btn.addEventListener('click', () => {
        if (state.selectedId !== view.config.id) {
          state.selectedId = view.config.id;
          connectLogStream(view.config.id);
          renderOverview(state.overview);
        }
      });
      listEl.appendChild(btn);
    }

    const current = data.connections.find((c) => c.config.id === state.selectedId);
    if (current) renderDetail(current);
  }

  function renderDetail(view) {
    $('emptyState').classList.add('hidden');
    $('detailView').classList.remove('hidden');

    const { config: cfg, status: st } = view;
    $('detailName').textContent = cfg.name;
    $('detailClientId').textContent = cfg.client_id || '未填写 ID';
    $('detailApiUrl').textContent = cfg.api_url || '未填写 API';
    $('detailRpcUrl').textContent = cfg.rpc_url || '未填写 RPC';

    const [stText, stCls] = stateLabel(st.state);
    const badge = $('detailStateBadge');
    badge.textContent = stText;
    badge.className = `status-badge ${stCls}`;

    const rpcBadge = $('detailRpcBadge');
    if (st.state !== 'running') {
      rpcBadge.textContent = 'RPC 未连接';
      rpcBadge.className = 'status-badge';
    } else if (st.runtime?.fresh && st.runtime?.rpc_registered) {
      rpcBadge.textContent = 'RPC 已注册';
      rpcBadge.className = 'status-badge badge-ok';
    } else {
      rpcBadge.textContent = '等待 RPC 心跳';
      rpcBadge.className = 'status-badge badge-warn';
    }

    const running = st.state === 'running' || st.state === 'starting';
    $('btnStart').disabled = running || !cfg.configured;
    $('btnStop').disabled = st.state === 'stopped';
    $('btnRestart').disabled = !cfg.configured;

    $('detailRuntimeMsg').textContent = st.runtime?.message || '—';
    $('kvPid').textContent = st.pid > 0 ? String(st.pid) : '—';
    $('kvUptime').textContent = st.state === 'running' ? formatDuration(st.started_at) : '—';
    $('kvRestarts').textContent = String(st.restarts || 0);
    $('kvWatchdog').textContent = cfg.watchdog_enabled
      ? `已开启 (${cfg.watchdog_timeout_s}s) · 自愈 ${st.watchdog_restarts || 0} 次`
      : '已关闭';

    const wb = $('watchdogBanner');
    if (st.last_watchdog_cause) {
      wb.textContent = `最近自愈：${st.last_watchdog_cause}（${new Date(st.last_watchdog_at).toLocaleString()}）`;
      wb.classList.remove('hidden');
    } else {
      wb.classList.add('hidden');
    }

    const eb = $('errorBanner');
    if (st.last_error) {
      eb.textContent = `最近异常：${st.last_error}`;
      eb.classList.remove('hidden');
    } else {
      eb.classList.add('hidden');
    }

    const tunnels = st.runtime?.tunnels || [];
    $('tunnelSummary').textContent = `${st.runtime?.running || 0} / ${tunnels.length} 运行中`;
    const tList = $('tunnelList');
    if (tunnels.length === 0) {
      tList.innerHTML = '<div class="empty-mini">暂无上报隧道（客户端连接 Master 后自动同步）</div>';
    } else {
      tList.innerHTML = '';
      for (const t of tunnels) {
        const row = document.createElement('div');
        row.className = 'tunnel-row';
        const ok = t.status === 'running';
        row.innerHTML = `
          <div>
            <div class="tunnel-name"></div>
            <div class="tunnel-sub mono"></div>
          </div>
          <span class="status-badge ${ok ? 'badge-ok' : 'badge-warn'}"></span>
        `;
        row.querySelector('.tunnel-name').textContent = t.name;
        row.querySelector('.tunnel-sub').textContent = `Server: ${t.server_id || 'default'}`;
        row.querySelector('.status-badge').textContent = ok ? '运行中' : t.status;
        tList.appendChild(row);
      }
    }
  }

  function renderLogs() {
    const q = $('logFilter').value.trim().toLowerCase();
    const term = $('logTerminal');
    const frag = document.createDocumentFragment();
    for (const entry of state.logs) {
      if (q && !entry.text.toLowerCase().includes(q)) continue;
      const div = document.createElement('div');
      div.className = `log-line ${entry.level === 'warn' ? 'log-warn' : entry.level === 'error' ? 'log-error' : ''}`;
      const ts = new Date(entry.at).toLocaleTimeString('zh-CN', { hour12: false });
      const timeSpan = document.createElement('span');
      timeSpan.className = 'log-time';
      timeSpan.textContent = ts;
      div.appendChild(timeSpan);
      div.appendChild(document.createTextNode(entry.text));
      frag.appendChild(div);
    }
    term.innerHTML = '';
    term.appendChild(frag);
    if ($('logAutoScroll').checked) {
      term.scrollTop = term.scrollHeight;
    }
  }

  function closeLogStream() {
    if (state.logStream) {
      state.logStream.close();
      state.logStream = null;
    }
    state.logs = [];
    $('logTerminal').innerHTML = '';
  }

  function connectLogStream(connId) {
    closeLogStream();
    if (!connId) return;
    const es = new EventSource(`/api/connections/${encodeURIComponent(connId)}/logs/stream`);
    state.logStream = es;
    es.addEventListener('init', (ev) => {
      state.logs = JSON.parse(ev.data || '[]');
      renderLogs();
    });
    es.addEventListener('log', (ev) => {
      const entry = JSON.parse(ev.data);
      state.logs.push(entry);
      if (state.logs.length > 800) state.logs.shift();
      renderLogs();
    });
  }

  function connectOverviewStream() {
    if (state.overviewStream) state.overviewStream.close();
    const es = new EventSource('/api/events');
    state.overviewStream = es;
    es.addEventListener('overview', (ev) => {
      $('sseStatus').innerHTML = '<span class="dot dot-ok"></span><span>实时同步中</span>';
      renderOverview(JSON.parse(ev.data));
    });
    es.onerror = () => {
      $('sseStatus').innerHTML = '<span class="dot dot-warn"></span><span>连接重试中...</span>';
    };
  }

  // Modal helpers
  function openModal(view) {
    state.editingId = view ? view.config.id : null;
    $('modalTitle').textContent = view ? `编辑连接 · ${view.config.name}` : '新建面板连接';
    $('pasteCmd').value = '';
    $('parseHint').textContent = '';

    if (view) {
      const c = view.config;
      $('fName').value = c.name;
      $('fClientId').value = c.client_id;
      $('fSecret').value = '';
      $('secretTip').textContent = c.has_secret ? `（已保存 ${c.secret_length} 位密钥，留空则保持不变）` : '';
      $('fApiUrl').value = c.api_url;
      $('fRpcUrl').value = c.rpc_url;
      $('fLogLevel').value = c.log_level || 'info';
      $('fWatchdogTimeout').value = c.watchdog_timeout_s || 45;
      $('fAutoStart').checked = Boolean(c.auto_start);
      $('fWatchdog').checked = Boolean(c.watchdog_enabled);
      $('fRemoteShell').checked = Boolean(c.enable_remote_shell);
      $('fFunctions').checked = Boolean(c.enable_functions);
    } else {
      $('fName').value = '';
      $('fClientId').value = '';
      $('fSecret').value = '';
      $('secretTip').textContent = '';
      $('fApiUrl').value = 'https://frpp.linkzen.cc:443';
      $('fRpcUrl').value = 'wss://frpp.linkzen.cc:443';
      $('fLogLevel').value = 'info';
      $('fWatchdogTimeout').value = 45;
      $('fAutoStart').checked = true;
      $('fWatchdog').checked = true;
      $('fRemoteShell').checked = false;
      $('fFunctions').checked = false;
    }
    $('connModal').classList.remove('hidden');
  }

  function closeModal() {
    $('connModal').classList.add('hidden');
  }

  function collectForm(startOrRestart) {
    return {
      name: $('fName').value.trim(),
      client_id: $('fClientId').value.trim(),
      client_secret: $('fSecret').value.trim(),
      api_url: $('fApiUrl').value.trim(),
      rpc_url: $('fRpcUrl').value.trim(),
      log_level: $('fLogLevel').value,
      watchdog_timeout_s: Number($('fWatchdogTimeout').value) || 45,
      auto_start: $('fAutoStart').checked,
      watchdog_enabled: $('fWatchdog').checked,
      enable_remote_shell: $('fRemoteShell').checked,
      enable_functions: $('fFunctions').checked,
      start_now: startOrRestart,
      restart_now: startOrRestart,
    };
  }

  async function submitModal(startOrRestart) {
    try {
      const payload = collectForm(startOrRestart);
      if (state.editingId) {
        await api('PUT', `/api/connections/${encodeURIComponent(state.editingId)}`, payload);
        toast(startOrRestart ? '配置已保存并重启' : '配置已保存', 'ok');
      } else {
        const created = await api('POST', '/api/connections', payload);
        state.selectedId = created.config.id;
        connectLogStream(state.selectedId);
        toast(startOrRestart ? '已创建并启动连接' : '连接已创建', 'ok');
      }
      closeModal();
    } catch (e) {
      toast(e.message, 'err');
    }
  }

  function bindEvents() {
    $('btnNewConn').addEventListener('click', () => openModal(null));
    $('btnEmptyCreate').addEventListener('click', () => openModal(null));
    $('btnCloseModal').addEventListener('click', closeModal);
    $('btnCancelModal').addEventListener('click', closeModal);
    $('btnSaveOnly').addEventListener('click', () => submitModal(false));
    $('btnSaveStart').addEventListener('click', () => submitModal(true));

    $('btnParseCmd').addEventListener('click', async () => {
      const cmd = $('pasteCmd').value.trim();
      if (!cmd) return;
      try {
        const res = await api('POST', '/api/parse-command', { command: cmd });
        if (res.client_id) {
          $('fClientId').value = res.client_id;
          if (!$('fName').value.trim()) $('fName').value = res.client_id;
        }
        if (res.secret) $('fSecret').value = res.secret;
        if (res.api_url) $('fApiUrl').value = res.api_url;
        if (res.rpc_url) $('fRpcUrl').value = res.rpc_url;
        const msg = res.missing?.length
          ? `已解析部分字段，仍缺少：${res.missing.join('、')}`
          : '✅ 解析成功，已自动填充所有连接字段';
        $('parseHint').textContent = msg;
      } catch (e) {
        $('parseHint').textContent = `❌ ${e.message}`;
      }
    });

    $('btnStart').addEventListener('click', async () => {
      try {
        await api('POST', `/api/connections/${encodeURIComponent(state.selectedId)}/start`);
        toast('已发送启动指令', 'ok');
      } catch (e) { toast(e.message, 'err'); }
    });

    $('btnStop').addEventListener('click', async () => {
      try {
        await api('POST', `/api/connections/${encodeURIComponent(state.selectedId)}/stop`);
        toast('客户端已停止', 'ok');
      } catch (e) { toast(e.message, 'err'); }
    });

    $('btnRestart').addEventListener('click', async () => {
      try {
        await api('POST', `/api/connections/${encodeURIComponent(state.selectedId)}/restart`);
        toast('已重启客户端', 'ok');
      } catch (e) { toast(e.message, 'err'); }
    });

    $('btnEdit').addEventListener('click', () => {
      const cur = state.overview?.connections?.find((c) => c.config.id === state.selectedId);
      if (cur) openModal(cur);
    });

    $('btnDelete').addEventListener('click', async () => {
      const cur = state.overview?.connections?.find((c) => c.config.id === state.selectedId);
      if (!cur || !confirm(`确定删除连接「${cur.config.name}」？这将停止对应客户端并清理其运行目录。`)) return;
      try {
        await api('DELETE', `/api/connections/${encodeURIComponent(cur.config.id)}`);
        toast('连接已删除', 'ok');
      } catch (e) { toast(e.message, 'err'); }
    });

    $('btnRunProbe').addEventListener('click', async () => {
      const targets = [$('probeLocal').value.trim(), $('probePublic').value.trim()].filter(Boolean);
      if (targets.length === 0) {
        toast('请至少填写一个本地端口或公网地址', 'err');
        return;
      }
      const btn = $('btnRunProbe');
      btn.disabled = true;
      btn.textContent = '探测中...';
      try {
        const res = await api('POST', '/api/probe', { targets });
        const box = $('probeResults');
        box.innerHTML = '';
        for (const item of res.results) {
          const card = document.createElement('div');
          card.className = 'probe-item';
          card.innerHTML = `
            <div style="min-width:0">
              <div class="mono" style="white-space:nowrap;overflow:hidden;text-overflow:ellipsis"></div>
              <div class="muted-text"></div>
            </div>
            <span class="status-badge ${item.reachable ? 'badge-ok' : 'badge-err'}">${item.reachable ? '可达' : '异常'}</span>
          `;
          card.querySelector('.mono').textContent = item.target;
          card.querySelector('.muted-text').textContent = item.message;
          box.appendChild(card);
        }
        box.classList.remove('hidden');
      } catch (e) {
        toast(e.message, 'err');
      } finally {
        btn.disabled = false;
        btn.textContent = '立即探测';
      }
    });

    $('logFilter').addEventListener('input', renderLogs);
    $('btnCopyLogs').addEventListener('click', async () => {
      const text = state.logs.map((e) => `[${new Date(e.at).toLocaleTimeString('zh-CN', { hour12: false })}] ${e.text}`).join('\n');
      await navigator.clipboard.writeText(text);
      toast('已复制日志到剪贴板', 'ok');
    });
    $('btnClearLogs').addEventListener('click', async () => {
      if (!state.selectedId) return;
      await api('DELETE', `/api/connections/${encodeURIComponent(state.selectedId)}/logs`);
      state.logs = [];
      renderLogs();
    });
  }

  initTheme();
  bindEvents();
  connectOverviewStream();
})();

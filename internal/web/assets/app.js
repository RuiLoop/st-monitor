    let es = null;
    let monitorEs = null;
    let currentRecordings = [];
    let currentMonitors = [];
    let hasRecordingsSnapshot = false;
    const previewOrientCache = new Map();

    function onPreviewLoad(img) {
        const w = img.naturalWidth;
        const h = img.naturalHeight;
        if (!w || !h) return;
        const key = decodeURIComponent(img.getAttribute('data-model') || '').trim().toLowerCase();
        const portrait = h > w;
        if (key) {
            previewOrientCache.set(key, { portrait });
        }
        if (portrait) {
            img.classList.add('portrait');
        } else {
            img.classList.remove('portrait');
        }
    }

    function formatBytes(bytes) {
        if (!bytes || bytes <= 0) return '0.00 MB';
        return (bytes / (1024 * 1024)).toFixed(2) + ' MB';
    }

    function formatDuration(totalSeconds) {
        const secs = Math.max(0, Math.floor(totalSeconds || 0));
        const h = String(Math.floor(secs / 3600)).padStart(2, '0');
        const m = String(Math.floor((secs % 3600) / 60)).padStart(2, '0');
        const s = String(secs % 60).padStart(2, '0');
        return `${h}:${m}:${s}`;
    }

    function escapeHTML(str) {
        return String(str ?? '').replace(/[&<>"']/g, s => ({
            '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;'
        }[s]));
    }

    function showToast(message, type = 'error', duration = 3600) {
        const container = document.getElementById('toastContainer');
        if (!container) return;
        const icons = { error: '!', success: '✓', info: 'i' };
        const toast = document.createElement('div');
        toast.className = `toast toast-${type}`;
        toast.innerHTML = `
            <span class="toast-icon">${icons[type] || 'i'}</span>
            <span class="toast-msg">${escapeHTML(message)}</span>
            <button type="button" class="toast-close" aria-label="关闭">&times;</button>
        `;
        const dismiss = () => {
            if (toast.dataset.closing) return;
            toast.dataset.closing = '1';
            toast.classList.add('is-leaving');
            setTimeout(() => toast.remove(), 180);
        };
        toast.querySelector('.toast-close').addEventListener('click', dismiss);
        container.appendChild(toast);
        if (duration > 0) {
            setTimeout(dismiss, duration);
        }
    }

    function showConfirm({ title = '确认操作', message = '', confirmText = '确定', danger = false } = {}) {
        return new Promise(resolve => {
            const modal = document.getElementById('confirmModal');
            const titleEl = document.getElementById('confirmTitle');
            const msgEl = document.getElementById('confirmMsg');
            const okBtn = document.getElementById('confirmOkBtn');
            const cancelBtn = document.getElementById('confirmCancelBtn');

            titleEl.textContent = title;
            msgEl.textContent = message;
            okBtn.textContent = confirmText;
            okBtn.className = danger ? 'btn-danger' : 'btn-warning';
            modal.hidden = false;

            const cleanup = result => {
                modal.hidden = true;
                okBtn.removeEventListener('click', onOk);
                cancelBtn.removeEventListener('click', onCancel);
                modal.removeEventListener('click', onBackdrop);
                document.removeEventListener('keydown', onKeydown);
                resolve(result);
            };
            const onOk = () => cleanup(true);
            const onCancel = () => cleanup(false);
            const onBackdrop = e => { if (e.target === modal) cleanup(false); };
            const onKeydown = e => { if (e.key === 'Escape') cleanup(false); };

            okBtn.addEventListener('click', onOk);
            cancelBtn.addEventListener('click', onCancel);
            modal.addEventListener('click', onBackdrop);
            document.addEventListener('keydown', onKeydown);
            okBtn.focus();
        });
    }

    const desktopSettingsButton = document.getElementById('desktopSettingsButton');
    const desktopSettingsModal = document.getElementById('desktopSettingsModal');
    const desktopSettingsForm = document.getElementById('desktopSettingsForm');
    const desktopProxyInput = document.getElementById('desktopProxy');
    const desktopOutDirInput = document.getElementById('desktopOutDir');
    const desktopSettingsError = document.getElementById('desktopSettingsError');
    const desktopSettingsSave = document.getElementById('desktopSettingsSave');
    const desktopChooseDirectory = document.getElementById('desktopChooseDirectory');

    async function readDesktopSettings() {
        const response = await fetch('/desktop/settings', { cache: 'no-store' });
        if (response.status === 404) return null;
        if (!response.ok) throw new Error('无法读取桌面设置');
        return response.json();
    }

    readDesktopSettings().then(settings => {
        if (settings) desktopSettingsButton.hidden = false;
    }).catch(err => {
        console.error('读取桌面设置接口失败:', err);
    });

    desktopSettingsButton.addEventListener('click', async () => {
        desktopSettingsError.hidden = true;
        try {
            const settings = await readDesktopSettings();
            desktopProxyInput.value = settings.proxy || '';
            desktopOutDirInput.value = settings.out_dir || '';
            desktopSettingsModal.hidden = false;
            desktopProxyInput.focus();
        } catch (err) {
            showToast(err.message || '读取桌面设置失败', 'error');
        }
    });

    function closeDesktopSettings() {
        desktopSettingsModal.hidden = true;
    }

    document.getElementById('desktopSettingsCancel').addEventListener('click', closeDesktopSettings);
    desktopSettingsModal.addEventListener('click', event => {
        if (event.target === desktopSettingsModal) closeDesktopSettings();
    });
    document.addEventListener('keydown', event => {
        if (event.key === 'Escape' && !desktopSettingsModal.hidden) closeDesktopSettings();
    });

    desktopChooseDirectory.addEventListener('click', async () => {
        desktopSettingsError.hidden = true;
        desktopChooseDirectory.disabled = true;
        try {
            const response = await fetch('/desktop/select-output-dir', {
                method: 'POST',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify({ directory: desktopOutDirInput.value })
            });
            const result = await response.json();
            if (!response.ok) throw new Error(result.error || '选择目录失败');
            if (result.path) desktopOutDirInput.value = result.path;
        } catch (err) {
            desktopSettingsError.textContent = err.message || '选择目录失败';
            desktopSettingsError.hidden = false;
        } finally {
            desktopChooseDirectory.disabled = false;
        }
    });

    desktopSettingsForm.addEventListener('submit', async event => {
        event.preventDefault();
        desktopSettingsError.hidden = true;
        desktopSettingsSave.disabled = true;
        desktopChooseDirectory.disabled = true;
        try {
            const response = await fetch('/desktop/settings', {
                method: 'POST',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify({
                    proxy: desktopProxyInput.value.trim(),
                    out_dir: desktopOutDirInput.value.trim()
                })
            });
            const result = await response.json();
            if (!response.ok) throw new Error(result.error || '保存桌面设置失败');
            if (!result.changed) {
                closeDesktopSettings();
                showToast('设置没有变化', 'info');
                return;
            }
            showToast('设置已保存，正在重启录制服务', 'success');
            window.setTimeout(() => window.location.reload(), 500);
        } catch (err) {
            desktopSettingsError.textContent = err.message || '保存桌面设置失败';
            desktopSettingsError.hidden = false;
        } finally {
            desktopSettingsSave.disabled = false;
            desktopChooseDirectory.disabled = false;
        }
    });

    async function stopRecording(modelName, btn) {
        const confirmed = await showConfirm({
            title: '停止录制',
            message: `确定要停止「${modelName}」的录制并封装保存吗？`,
            confirmText: '停止录制'
        });
        if (!confirmed) return;
        if (btn) btn.disabled = true;
        try {
            const res = await fetch('/api/recordings/stop', {
                method: 'POST',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify({ model_name: modelName })
            });
            const data = await res.json();
            if (!res.ok) {
                showToast(data.error || '停止失败', 'error');
            } else {
                showToast(`已停止「${modelName}」录制，正在封装文件`, 'info');
            }
        } catch (err) {
            showToast('请求停止接口失败: ' + err.message, 'error');
        } finally {
            if (btn) btn.disabled = false;
        }
    }

    function render(list) {
        const activeCount = list.filter(item => item.status === 'recording').length;
        const totalSegs = list.reduce((acc, item) => acc + (item.seg_count || 0), 0);
        const totalBytes = list.reduce((acc, item) => acc + (item.total_bytes || 0), 0);

        document.getElementById('statActive').textContent = activeCount;
        document.getElementById('statTotal').textContent = list.length;
        document.getElementById('statSegs').textContent = totalSegs;
        document.getElementById('statBytes').textContent = formatBytes(totalBytes);
        document.getElementById('lastSync').textContent = '已推送: ' + new Date().toLocaleTimeString('zh-CN', { hour12: false });
    }

    function onStopClick(btn) {
        const modelName = decodeURIComponent(btn.getAttribute('data-model') || '');
        stopRecording(modelName, btn);
    }

    async function refreshOnce() {
        try {
            const [recRes, monRes] = await Promise.all([
                fetch('/api/recordings', { cache: 'no-store' }),
                fetch('/api/monitors', { cache: 'no-store' })
            ]);
            const recData = await recRes.json();
            const monData = await monRes.json();
            hasRecordingsSnapshot = true;
            currentRecordings = Array.isArray(recData.recordings) ? recData.recordings : [];
            currentMonitors = Array.isArray(monData.monitors) ? monData.monitors : [];
            render(currentRecordings);
            renderMonitors(currentMonitors);
        } catch (err) {
            document.getElementById('lastSync').textContent = '拉取失败: ' + err.message;
        }
    }

    function buildMonitorParts(item, recMap) {
        const nameKey = String(item.username || '').trim().toLowerCase();
        const rec = recMap.get(nameKey);
        const isRec = rec ? rec.status === 'recording' : (!hasRecordingsSnapshot && Boolean(item.recording));
        const isRemux = Boolean(rec && rec.status === 'remuxing');
        const actionState = isRec ? 'recording' : (isRemux ? 'remuxing' : 'idle');
        const encodedName = encodeURIComponent(item.username);
        const errMsg = (rec && rec.last_error) || item.last_error || '';
        const roomText = item.online ? (item.public ? '公开房间' : '非公开') : '离线';

        let rightBadgeHTML = '';
        if (isRec) {
            rightBadgeHTML = '<span class="badge badge-overlay is-recording"><span class="rec-dot"></span>录制中</span>';
        } else if (isRemux) {
            rightBadgeHTML = '<span class="badge badge-overlay is-remuxing">转封装中</span>';
        }

        const badgesHTML = `
            <span class="badge badge-overlay ${item.online ? 'is-online' : ''}">${item.online ? '在线' : '离线'}</span>
            ${rightBadgeHTML}
        `;

        const statsHTML = rec ? `
            <div class="monitor-rec-stats">
                <div class="stat-cell">
                    <span class="stat-cell-label">分辨率</span>
                    <span class="stat-cell-val">${escapeHTML(rec.resolution || '-')}</span>
                </div>
                <div class="stat-cell">
                    <span class="stat-cell-label">时长</span>
                    <span class="stat-cell-val">${formatDuration((rec.seg_count || 0) * 2)}</span>
                </div>
                <div class="stat-cell">
                    <span class="stat-cell-label">已写入</span>
                    <span class="stat-cell-val">${formatBytes(rec.total_bytes)}</span>
                </div>
            </div>` : '<div class="monitor-idle-hint">当前未录制</div>';

        const infoHTML = `
            <div class="monitor-title-row">
                <div class="monitor-name" title="${escapeHTML(item.username)}">${escapeHTML(item.username)}</div>
                <span class="monitor-room">${escapeHTML(roomText)}</span>
            </div>
            ${statsHTML}
            ${errMsg ? `<div class="err-text">${escapeHTML(errMsg)}</div>` : ''}
        `;

        const autoRecord = Boolean(item.auto_record);
        const autoHTML = `
            <span class="monitor-auto-label">自动录制 <small>公开在线自动录</small></span>
            <label class="switch" title="开启后，主播在线公开时自动开始录制，下线或离开公开房自动停止并封装">
                <input type="checkbox" ${autoRecord ? 'checked' : ''} data-model="${encodedName}" onchange="onToggleAutoRecord(this)">
                <span class="slider"></span>
            </label>
        `;

        let primaryBtn = `<button data-model="${encodedName}" onclick="onRecordMonitorClick(this)">开始录制</button>`;
        if (isRec) {
            primaryBtn = `<button class="btn-warning" data-model="${encodedName}" onclick="onStopClick(this)">停止录制</button>`;
        } else if (isRemux) {
            primaryBtn = `<button class="btn-secondary" disabled>转封装中...</button>`;
        }
        const actionHTML = `
            ${primaryBtn}
            <button class="btn-danger" data-model="${encodedName}" onclick="onRemoveMonitorClick(this)">移除</button>
        `;

        return { nameKey, encodedName, actionState, autoRecord, isRec, badgesHTML, infoHTML, autoHTML, actionHTML };
    }

    function createPreviewNode(snapURL, username, parts) {
        const orient = previewOrientCache.get(parts.nameKey);
        const previewClass = orient && orient.portrait ? 'monitor-preview portrait' : 'monitor-preview';
        const tmp = document.createElement('div');
        tmp.innerHTML = snapURL
            ? `<img class="${previewClass}" src="${escapeHTML(snapURL)}" data-model="${parts.encodedName}" onload="onPreviewLoad(this)" alt="${escapeHTML(username)} 快照">`
            : '<div class="monitor-preview-empty">暂无预览画面</div>';
        return tmp.firstElementChild;
    }

    function renderMonitors(list) {
        const el = document.getElementById('monitorList');
        if (!list.length) {
            el.className = 'empty';
            el.textContent = '尚未添加监控主播';
            return;
        }

        const recMap = new Map();
        for (const rec of currentRecordings) {
            if (rec && rec.model_name) {
                recMap.set(String(rec.model_name).trim().toLowerCase(), rec);
            }
        }

        el.className = 'monitor-grid';
        const existingCards = Array.from(el.children);
        const canPatchInPlace = existingCards.length === list.length &&
            existingCards.every((node, i) => node.dataset && node.dataset.modelKey === String(list[i].username || '').trim().toLowerCase());

        if (canPatchInPlace) {
            list.forEach((item, i) => {
                const card = existingCards[i];
                const parts = buildMonitorParts(item, recMap);
                const snapURL = item.snapshot_url || '';
                const mediaEl = card.querySelector('.monitor-media');
                const curPreview = mediaEl ? mediaEl.querySelector('.monitor-preview, .monitor-preview-empty') : null;
                const prevSnap = card.dataset.snapshotUrl || '';

                card.classList.toggle('is-recording', parts.isRec);

                if (mediaEl && (snapURL !== prevSnap || !curPreview)) {
                    const nextPreview = createPreviewNode(snapURL, item.username, parts);
                    if (curPreview) {
                        curPreview.replaceWith(nextPreview);
                    } else {
                        mediaEl.prepend(nextPreview);
                    }
                    card.dataset.snapshotUrl = snapURL;
                }

                const badgesEl = card.querySelector('.monitor-badges');
                if (badgesEl) badgesEl.innerHTML = parts.badgesHTML;

                const infoEl = card.querySelector('.monitor-info');
                if (infoEl) infoEl.innerHTML = parts.infoHTML;

                const autoEl = card.querySelector('.monitor-auto-row');
                if (autoEl && card.dataset.autoRecord !== String(parts.autoRecord)) {
                    const cb = autoEl.querySelector('input[type="checkbox"]');
                    if (cb) {
                        cb.checked = parts.autoRecord;
                    } else {
                        autoEl.innerHTML = parts.autoHTML;
                    }
                    card.dataset.autoRecord = String(parts.autoRecord);
                }

                const actionEl = card.querySelector('.monitor-action');
                if (actionEl && card.dataset.actionState !== parts.actionState) {
                    actionEl.innerHTML = parts.actionHTML;
                    card.dataset.actionState = parts.actionState;
                }
            });
            return;
        }

        el.innerHTML = list.map(item => {
            const parts = buildMonitorParts(item, recMap);
            const orient = previewOrientCache.get(parts.nameKey);
            const previewClass = orient && orient.portrait ? 'monitor-preview portrait' : 'monitor-preview';
            const snapURL = item.snapshot_url || '';
            const previewHTML = snapURL
                ? `<img class="${previewClass}" src="${escapeHTML(snapURL)}" data-model="${parts.encodedName}" onload="onPreviewLoad(this)" alt="${escapeHTML(item.username)} 快照">`
                : '<div class="monitor-preview-empty">暂无预览画面</div>';
            return `
          <article class="monitor-card ${parts.isRec ? 'is-recording' : ''}" data-model-key="${escapeHTML(parts.nameKey)}" data-snapshot-url="${escapeHTML(snapURL)}" data-action-state="${parts.actionState}" data-auto-record="${String(parts.autoRecord)}">
            <div class="monitor-media">
              ${previewHTML}
              <div class="monitor-badges">${parts.badgesHTML}</div>
            </div>
            <div class="monitor-body">
              <div class="monitor-info">${parts.infoHTML}</div>
              <div class="monitor-auto-row">${parts.autoHTML}</div>
              <div class="monitor-action">${parts.actionHTML}</div>
            </div>
          </article>`;
        }).join('');
    }
    function setAddMonitorLoading(loading) {
        const input = document.getElementById('monitorName');
        const btn = document.getElementById('monitorSubmitBtn');
        if (input) input.disabled = loading;
        if (btn) {
            btn.disabled = loading;
            btn.innerHTML = loading
                ? '<span class="btn-loading"><span class="btn-spinner"></span>添加中...</span>'
                : '添加监控';
        }
    }

    function upsertMonitorAndRender(monitor) {
        if (!monitor || !monitor.username) return;
        const targetKey = String(monitor.username).trim().toLowerCase();
        const idx = currentMonitors.findIndex(item => String(item.username || '').trim().toLowerCase() === targetKey);
        if (idx >= 0) {
            currentMonitors[idx] = monitor;
        } else {
            currentMonitors = [...currentMonitors, monitor].sort((a, b) =>
                String(a.username || '').toLowerCase().localeCompare(String(b.username || '').toLowerCase())
            );
        }
        renderMonitors(currentMonitors);
    }

    document.getElementById('monitorForm').addEventListener('submit', async event => {
        event.preventDefault();
        const input = document.getElementById('monitorName');
        const username = input.value.trim();
        if (!username) {
            showToast('请输入主播用户名', 'error');
            return;
        }
        setAddMonitorLoading(true);
        let shouldWaitRender = false;
        try {
            const res = await fetch('/api/monitors', {
                method: 'POST',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify({ username })
            });
            const data = await res.json();
            if (!res.ok) {
                showToast(data.error || '添加失败', 'error');
                return;
            }
            if (data && data.monitor) {
                upsertMonitorAndRender(data.monitor);
            }
            input.value = '';
            shouldWaitRender = true;
            requestAnimationFrame(() => {
                setAddMonitorLoading(false);
                showToast(`已添加监控「${(data && data.monitor && data.monitor.username) || username}」`, 'success');
            });
        } catch (err) {
            showToast('请求添加监控失败: ' + err.message, 'error');
        } finally {
            if (!shouldWaitRender) {
                setAddMonitorLoading(false);
            }
        }
    });
    async function onToggleAutoRecord(input) {
        const username = decodeURIComponent(input.getAttribute('data-model') || '');
        if (!username) return;
        const enabled = Boolean(input.checked);
        input.disabled = true;
        try {
            const res = await fetch('/api/monitors/auto-record', {
                method: 'POST',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify({ username, auto_record: enabled })
            });
            const data = await res.json();
            if (!res.ok) {
                input.checked = !enabled;
                showToast(data.error || '更新自动录制状态失败', 'error');
            } else {
                const card = input.closest('.monitor-card');
                if (card) card.dataset.autoRecord = String(enabled);
                showToast(`已${enabled ? '开启' : '关闭'}「${username}」自动录制`, 'success');
            }
        } catch (err) {
            input.checked = !enabled;
            showToast('请求自动录制接口失败: ' + err.message, 'error');
        } finally {
            input.disabled = false;
        }
    }
    async function onRecordMonitorClick(btn) {
        const username = decodeURIComponent(btn.getAttribute('data-model') || '');
        if (!username) return;
        btn.disabled = true;
        try {
            const res = await fetch('/api/monitors/record', {
                method: 'POST',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify({ username })
            });
            const data = await res.json();
            if (!res.ok && res.status !== 409) {
                showToast(data.error || '启动录制失败', 'error');
            } else if (res.status === 409) {
                showToast(data.message || '该主播已在录制中', 'info');
            }
        } catch (err) {
            showToast('请求录制接口失败: ' + err.message, 'error');
        } finally {
            btn.disabled = false;
        }
    }
    async function onRemoveMonitorClick(btn) {
        const username = decodeURIComponent(btn.getAttribute('data-model') || '');
        if (!username) return;
        const key = username.trim().toLowerCase();
        const active = currentRecordings.some(r => r.status === 'recording' && String(r.model_name || '').trim().toLowerCase() === key);
        if (active) {
            const confirmed = await showConfirm({
                title: '移除并停止录制',
                message: `「${username}」当前正在录制，移除后将停止录制并封装保存，确定继续吗？`,
                confirmText: '确认移除',
                danger: true
            });
            if (!confirmed) return;
        }
        removeMonitor(username, btn);
    }

    async function removeMonitor(username, btn) {
        if (btn) btn.disabled = true;
        try {
            const res = await fetch('/api/monitors?username=' + encodeURIComponent(username), { method: 'DELETE' });
            if (!res.ok) {
                let msg = '移除失败';
                try {
                    const data = await res.json();
                    if (data && data.error) msg = data.error;
                } catch (_) {}
                showToast(msg, 'error');
            } else {
                showToast(`已移除「${username}」`, 'info');
            }
        } catch (err) {
            showToast('请求移除接口失败: ' + err.message, 'error');
        } finally {
            if (btn) btn.disabled = false;
        }
    }
    function connectMonitorStream() {
        if (monitorEs) monitorEs.close();
        monitorEs = new EventSource('/api/monitors/stream');
        monitorEs.addEventListener('monitors', event => {
            try {
                const data = JSON.parse(event.data);
                currentMonitors = Array.isArray(data.monitors) ? data.monitors : [];
                renderMonitors(currentMonitors);
            } catch (err) {
                console.error('解析监控推送失败:', err);
            }
        });
    }

    function connectStream() {
        const stateEl = document.getElementById('streamState');
        if (es) es.close();
        es = new EventSource('/api/recordings/stream');

        es.onopen = () => {
            stateEl.textContent = 'SSE 实时已连接';
            stateEl.className = 'live-dot';
        };

        es.addEventListener('recordings', event => {
            try {
                const data = JSON.parse(event.data);
                hasRecordingsSnapshot = true;
                currentRecordings = Array.isArray(data.recordings) ? data.recordings : [];
                render(currentRecordings);
                renderMonitors(currentMonitors);
            } catch (err) {
                console.error('解析 SSE 数据失败:', err);
            }
        });

        es.onerror = () => {
            stateEl.textContent = 'SSE 重连中...';
            stateEl.className = 'live-dot offline';
        };
    }

    connectStream();
    connectMonitorStream();

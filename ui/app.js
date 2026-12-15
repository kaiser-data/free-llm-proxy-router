const providers = [
  { id: 'groq', name: 'Groq', env: 'GROQ_API_KEY', mark: 'G', keyUrl: 'https://console.groq.com/keys' },
  { id: 'gemini', name: 'Google AI Studio', env: 'GEMINI_API_KEY', mark: '✦', keyUrl: 'https://aistudio.google.com/app/apikey' },
  { id: 'openrouter', name: 'OpenRouter', env: 'OPENROUTER_API_KEY', mark: '◉', keyUrl: 'https://openrouter.ai/settings/keys' },
  { id: 'huggingface', name: 'Hugging Face', env: 'HF_API_KEY', mark: '🤗', keyUrl: 'https://huggingface.co/settings/tokens' },
  { id: 'mistral', name: 'Mistral AI', env: 'MISTRAL_API_KEY', mark: 'M', keyUrl: 'https://console.mistral.ai/api-keys' },
  { id: 'cerebras', name: 'Cerebras', env: 'CEREBRAS_API_KEY', mark: 'C', keyUrl: 'https://cloud.cerebras.ai' },
  { id: 'github-models', name: 'GitHub Models', env: 'GITHUB_TOKEN', mark: '⌘', keyUrl: 'https://github.com/settings/tokens' },
  { id: 'nvidia-nim', name: 'NVIDIA NIM', env: 'NVIDIA_API_KEY', mark: 'N', keyUrl: 'https://build.nvidia.com' },
];

const hasTauri = Boolean(window.__TAURI__?.core?.invoke);
const invoke = (command, args) => hasTauri ? window.__TAURI__.core.invoke(command, args) : Promise.reject(new Error(t('err.noTauri')));
const configured = new Set();
let running = false;
let busy = false;
let selectedProvider = null;
let toastTimer;
const $ = (selector) => document.querySelector(selector);

// Open website links in the user's default browser, outside the Tauri window.
document.addEventListener('click', async (event) => {
  const link = event.target.closest('a[href]');
  if (!link) return;
  if ((link.getAttribute('href') || '').startsWith('#')) return; // in-page navigation (sidebar)
  const url = new URL(link.href, window.location.href);
  if (!['http:', 'https:'].includes(url.protocol) || url.origin === window.location.origin) return;
  event.preventDefault();
  try {
    if (hasTauri) {
      await invoke('open_external_url', { url: url.href });
    } else {
      window.open(url.href, '_blank', 'noopener,noreferrer');
    }
  } catch (error) {
    showToast(errorText(error, 'toast.linkFail'));
  }
});

function renderProviders() {
  $('#provider-grid').innerHTML = providers.map((provider) => {
    const connected = configured.has(provider.env);
    return `<article class="provider-card ${connected ? 'connected' : ''}" data-id="${provider.id}">
      <div class="provider-head"><span class="provider-logo" data-provider="${provider.id}">${provider.mark}</span><span class="provider-state"><i></i>${connected ? t('provider.connected') : t('provider.todo')}</span></div>
      <h3 class="provider-name">${provider.name}</h3><div class="provider-tagline">${t(`provider.${provider.id}.tagline`)}</div>
      <button class="provider-configure" data-provider="${provider.id}">${connected ? t('provider.change') : t('provider.add')} <span>↗</span></button>
    </article>`;
  }).join('');
  $('#provider-grid').querySelectorAll('.provider-configure').forEach((button) => button.addEventListener('click', () => openKeyModal(button.dataset.provider)));
  const count = configured.size;
  $('#connected-count').textContent = count;
  $('#total-count').textContent = providers.length;
  $('#provider-heading-count').textContent = `(${providers.length})`;
  $('#nav-provider-count').textContent = count;
}

function updateStatus() {
  const indicator = $('#status-indicator');
  const button = $('#toggle-proxy');
  indicator.classList.toggle('running', running);
  button.classList.toggle('running', running);
  button.querySelector('.play-icon').textContent = running ? '■' : '▶';
  button.lastElementChild.textContent = running ? t('status.stop') : t('status.start');
  $('#status-title').textContent = running ? t('status.running') : t('status.ready');
  $('#status-description').textContent = running ? t('status.desc.running') : (configured.size ? t('status.desc.keys') : t('status.desc.nokey'));
  const port = localStorage.getItem('proxy-port') || $('#port-input')?.value || '8080';
  const address = $('#status-address');
  if (address) address.textContent = `localhost:${port}`;
  $('#endpoint-url').textContent = `http://localhost:${port}/v1`;
}

function showToast(message) {
  const toast = $('#toast');
  toast.textContent = message;
  toast.classList.add('show');
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => toast.classList.remove('show'), 2600);
}

function openKeyModal(providerId) {
  selectedProvider = providers.find((provider) => provider.id === providerId);
  const backdrop = document.createElement('div');
  backdrop.className = 'modal-backdrop';
  backdrop.innerHTML = `<section class="modal" role="dialog" aria-modal="true" aria-labelledby="modal-title">
    <div class="modal-top"><div><div class="modal-title" id="modal-title">${t('modal.title', { name: selectedProvider.name })}</div><div class="modal-subtitle">${t('modal.subtitle')}</div></div><button class="modal-close" aria-label="${t('modal.close')}">×</button></div>
    <label for="api-key-input">${t('modal.label')}</label><input id="api-key-input" type="password" placeholder="${t('modal.placeholder')}" autocomplete="off" spellcheck="false" />
    <div class="key-status ${configured.has(selectedProvider.env) ? '' : 'hidden'}">${t('modal.existing')}</div>
    <p class="modal-hint">${t('modal.hint')} <a href="${selectedProvider.keyUrl}" target="_blank" rel="noreferrer" style="color:#c7ec9f">${t('modal.getKey')}</a></p>
    <div class="modal-actions"><button class="modal-cancel">${t('modal.cancel')}</button><button class="modal-save">${t('modal.save')}</button></div>
  </section>`;
  document.body.append(backdrop);
  const input = backdrop.querySelector('input');
  input.focus();
  const close = () => backdrop.remove();
  backdrop.querySelector('.modal-close').addEventListener('click', close);
  backdrop.querySelector('.modal-cancel').addEventListener('click', close);
  backdrop.addEventListener('click', (event) => { if (event.target === backdrop) close(); });
  backdrop.querySelector('.modal-save').addEventListener('click', async () => {
    const value = input.value.trim();
    if (!value) { input.focus(); return; }
    try {
      await invoke('save_provider_key', { key: selectedProvider.env, value });
      configured.add(selectedProvider.env);
      renderProviders(); updateStatus(); close();
      showToast(t('toast.saved', { name: selectedProvider.name }));
    } catch (error) { showToast(errorText(error, 'toast.saveFail')); }
  });
  input.addEventListener('keydown', (event) => { if (event.key === 'Enter') backdrop.querySelector('.modal-save').click(); if (event.key === 'Escape') close(); });
}

$('#toggle-proxy').addEventListener('click', async () => {
  if (busy) return;
  busy = true;
  const button = $('#toggle-proxy'); button.disabled = true;
  try {
    if (running) { await invoke('stop_proxy'); running = false; showToast(t('toast.stopped')); }
    else {
      const port = Number($('#port-input')?.value || localStorage.getItem('proxy-port') || 8080);
      const strategy = $('#strategy-select')?.value || 'adaptive';
      await invoke('start_proxy', { port, strategy });
      running = true; showToast(t('toast.started'));
    }
  } catch (error) { showToast(errorText(error, 'toast.startFail')); }
  finally { busy = false; button.disabled = false; updateStatus(); }
});

$('#copy-endpoint').addEventListener('click', async () => {
  try { await navigator.clipboard.writeText($('#endpoint-url').textContent); showToast(t('toast.copied')); }
  catch { showToast($('#endpoint-url').textContent); }
});

function setLang(code) {
  if (!I18N[code]) return;
  currentLang = code;
  localStorage.setItem(LANG_STORAGE_KEY, code);
  applyI18n();
  renderProviders();
  updateStatus();
}

async function initialize() {
  const switcher = $('#lang-switch');
  Object.keys(I18N).forEach((code) => {
    const button = document.createElement('button');
    button.type = 'button';
    button.dataset.lang = code;
    button.textContent = code.toUpperCase();
    button.addEventListener('click', () => setLang(code));
    switcher.append(button);
  });
  currentLang = detectLang();
  applyI18n();
  $('#port-input').value = localStorage.getItem('proxy-port') || '8080';
  $('#strategy-select').value = localStorage.getItem('proxy-strategy') || 'adaptive';
  $('#port-input').addEventListener('input', () => {
    localStorage.setItem('proxy-port', $('#port-input').value || '8080');
    updateStatus();
  });
  $('#strategy-select').addEventListener('change', () => localStorage.setItem('proxy-strategy', $('#strategy-select').value));
  if (hasTauri) {
    try {
      const state = await invoke('proxy_status');
      configured.clear(); state.configured_keys.forEach((key) => configured.add(key));
      running = state.running;
      if (state.port) localStorage.setItem('proxy-port', String(state.port));
    } catch (error) { showToast(errorText(error, 'toast.statusFail')); }
  } else {
    document.body.classList.add('preview-mode');
  }
  renderProviders(); updateStatus();
}

initialize();

// VoiceKey 工具栏面板插件（Xime v3.8.1 TypeScript .xipk，display: direct）
//
// 能力：
//   1. 一键热切 VoiceKey 激活 Profile（极速单路省电 fast_qwen vs 隐私双路 privacy_dual vs 强脱敏/润色）
//   2. 展示上一句语音的豆包 / 千问双路候选，点选任意候选直接替换/上屏

const DEFAULT_BASE_URL = 'http://127.0.0.1:18766';
const KEY_TOKEN = 'token';
const KEY_BASE_URL = 'baseUrl';
const KEY_SELECTED_PROFILE = 'selectedProfile';
const REQ_TIMEOUT_MS = 2000;

interface VkProfileSummary {
  id: string;
  name: string;
  description?: string;
  active: boolean;
}

interface VkCandidate {
  provider_id: string;
  name?: string;
  text: string;
  latency_ms?: number;
  err?: string;
  selected?: boolean;
}

interface VkLastUtterance {
  has_utterance: boolean;
  session_id?: string;
  profile_id?: string;
  provider_id?: string;
  final_text?: string;
  latency_ms?: number;
  updated_at_ms?: number;
  candidates?: VkCandidate[];
}

const FALLBACK_PROFILE_OPTIONS = [
  '双路隐私主力|privacy_dual',
  '极速单路省电|fast_qwen',
  '强脱敏隐私双路|high_privacy_strong',
  '双路识别+润色|polish_dual',
];

let cachedActiveProfile = 'privacy_dual';
let cachedProfiles: VkProfileSummary[] = [];
let cachedLast: VkLastUtterance | null = null;
let lastStatusNote = '';
let pendingSelectProfile = '';

function getToken(): string {
  return (host.config.get(KEY_TOKEN) || '').trim();
}

function getBaseUrl(): string {
  const raw = (host.config.get(KEY_BASE_URL) || '').trim().replace(/\/+$/, '');
  return raw !== '' ? raw : DEFAULT_BASE_URL;
}

function isLoopbackHttp(url: string): boolean {
  return url.indexOf('http://127.0.0.1') === 0 || url.indexOf('http://localhost') === 0;
}

function authHeaders(withJson: boolean): Record<string, string> {
  const headers: Record<string, string> = {
    'X-VoiceKey-Token': getToken(),
  };
  if (withJson) {
    headers['Content-Type'] = 'application/json';
  }
  return headers;
}

function parseJsonSafe<T>(raw: string): T | null {
  try {
    return JSON.parse(raw) as T;
  } catch (_e) {
    return null;
  }
}

async function fetchBridgeState(): Promise<void> {
  const tok = getToken();
  const base = getBaseUrl();
  if (tok === '') {
    lastStatusNote = '请先在插件设置中填写 VoiceKey 本机回环 Token';
    return;
  }
  if (!isLoopbackHttp(base)) {
    lastStatusNote = '仅允许访问本机 127.0.0.1 回环地址';
    return;
  }

  try {
    const profResp = await host.http.request('GET', base + '/v1/profiles', authHeaders(false), null, REQ_TIMEOUT_MS);
    if (profResp.status === 200) {
      const data = parseJsonSafe<{ active_profile?: string; profiles?: VkProfileSummary[] }>(profResp.text);
      if (data) {
        if (typeof data.active_profile === 'string' && data.active_profile !== '') {
          cachedActiveProfile = data.active_profile;
          host.config.set(KEY_SELECTED_PROFILE, cachedActiveProfile);
        }
        if (Array.isArray(data.profiles)) {
          cachedProfiles = data.profiles;
        }
      }
      lastStatusNote = '已连接 127.0.0.1 · 当前配置: ' + cachedActiveProfile;
    } else if (profResp.status === 401) {
      lastStatusNote = '鉴权失败 (401)：请核对 VoiceKey 回环 Token';
      return;
    } else {
      lastStatusNote = '拉取配置失败: HTTP ' + String(profResp.status);
      return;
    }

    const lastResp = await host.http.request('GET', base + '/v1/last', authHeaders(false), null, REQ_TIMEOUT_MS);
    if (lastResp.status === 200) {
      const lastData = parseJsonSafe<VkLastUtterance>(lastResp.text);
      if (lastData) {
        cachedLast = lastData;
      }
    }
  } catch (e) {
    lastStatusNote = '未连接 VoiceKey 本地服务: ' + ((e as Error).message || '请打开 VoiceKey 激活桥接');
  }
}

async function switchProfile(profileId: string): Promise<void> {
  const pid = profileId.trim();
  if (pid === '') return;
  const tok = getToken();
  const base = getBaseUrl();
  if (tok === '' || !isLoopbackHttp(base)) {
    lastStatusNote = '请检查回环地址与 Token 设置';
    return;
  }
  try {
    const body = new TextEncoder().encode(JSON.stringify({ profile_id: pid }));
    const resp = await host.http.request('POST', base + '/v1/profile', authHeaders(true), body, REQ_TIMEOUT_MS);
    if (resp.status === 200) {
      const data = parseJsonSafe<{ active_profile?: string; profiles?: VkProfileSummary[] }>(resp.text);
      cachedActiveProfile = (data && data.active_profile) ? data.active_profile : pid;
      if (data && Array.isArray(data.profiles)) {
        cachedProfiles = data.profiles;
      }
      host.config.set(KEY_SELECTED_PROFILE, cachedActiveProfile);
      lastStatusNote = '✓ 已热切至: ' + cachedActiveProfile;
    } else {
      lastStatusNote = '切换失败: HTTP ' + String(resp.status);
    }
  } catch (e) {
    lastStatusNote = '切换失败: ' + ((e as Error).message || '网络错误');
  }
}

function buildProfileSelectOptions(): string[] {
  if (cachedProfiles.length === 0) return FALLBACK_PROFILE_OPTIONS;
  return cachedProfiles.map((p) => (p.name || p.id) + '|' + p.id);
}

function buildCandidateItems(): XimePanelItem[] {
  const last = cachedLast;
  if (!last || !last.has_utterance) return [];

  const items: XimePanelItem[] = [];
  const seen: Record<string, boolean> = {};

  if (Array.isArray(last.candidates)) {
    for (let i = 0; i < last.candidates.length; i++) {
      const c = last.candidates[i];
      const txt = (c.text || '').trim();
      if (txt === '' || seen[txt]) continue;
      seen[txt] = true;
      items.push({
        id: 'cand_' + (c.provider_id || String(i)),
        text: txt,
      });
    }
  }

  const finalText = (last.final_text || '').trim();
  if (finalText !== '' && !seen[finalText]) {
    items.unshift({
      id: 'cand_final',
      text: finalText,
    });
  }
  return items;
}

function buildLastSummary(): string {
  const last = cachedLast;
  if (!last || !last.has_utterance) {
    return lastStatusNote || '暂无上一句双路语音记录，长按空格说话即可生成候选';
  }
  const parts: string[] = [];
  if (last.profile_id) parts.push('方案:' + last.profile_id);
  if (last.provider_id) parts.push('首选:' + last.provider_id);
  if (last.latency_ms && last.latency_ms > 0) parts.push(String(last.latency_ms) + 'ms');
  if (Array.isArray(last.candidates) && last.candidates.length > 0) {
    const chs = last.candidates
      .filter((c) => (c.text || '').trim() !== '')
      .map((c) => (c.name || c.provider_id) + (c.latency_ms ? '(' + String(c.latency_ms) + 'ms)' : ''));
    if (chs.length > 0) parts.push('通道:' + chs.join('/'));
  }
  return parts.join(' · ');
}

function buildControlsUi(): XimeUiNode[] {
  const current = pendingSelectProfile || cachedActiveProfile || host.config.get(KEY_SELECTED_PROFILE) || 'privacy_dual';
  return [
    {
      type: 'select',
      key: KEY_SELECTED_PROFILE,
      label: '配置',
      value: current,
      options: buildProfileSelectOptions(),
    },
    { type: 'button', key: 'profile:fast_qwen', label: '⚡单路省电' },
    { type: 'button', key: 'profile:privacy_dual', label: '🛡️双路主力' },
    { type: 'button', key: 'refresh', label: '🔄刷新' },
    { type: 'text', value: buildLastSummary(), style: 'caption' },
  ];
}

const plugin = definePlugin({
  settings: {
    schema(): XimeUiNode[] {
      return [
        {
          key: KEY_TOKEN,
          label: '本机回环 Token',
          type: 'secret',
          required: true,
          placeholder: '与 VoiceKey 双路语音插件填写同一 Token',
          helpText: '在 VoiceKey App 首页点击“复制本机回环 Token”粘贴至此',
        },
        {
          key: KEY_BASE_URL,
          label: '回环 HTTP 地址',
          type: 'text',
          defaultValue: DEFAULT_BASE_URL,
          placeholder: DEFAULT_BASE_URL,
          helpText: '仅支持本机 127.0.0.1 回环桥接',
        },
      ];
    },
  },

  panel: {
    async state(_input: XimePanelInput): Promise<XimePanelState> {
      if (pendingSelectProfile !== '' && pendingSelectProfile !== cachedActiveProfile) {
        const target = pendingSelectProfile;
        pendingSelectProfile = '';
        await switchProfile(target);
      }
      await fetchBridgeState();
      return {
        inputText: '',
        items: buildCandidateItems(),
        ui: buildControlsUi(),
        loading: false,
      };
    },

    onInput(input: XimePanelInputEvent): void {
      if (input.key === KEY_SELECTED_PROFILE && input.value) {
        pendingSelectProfile = input.value;
        host.config.set(KEY_SELECTED_PROFILE, input.value);
        void switchProfile(input.value);
      }
    },

    async onAction(input: XimePanelActionEvent): Promise<void> {
      const id = input.actionId || '';
      if (id.indexOf('profile:') === 0) {
        const target = id.substring('profile:'.length);
        pendingSelectProfile = '';
        await switchProfile(target);
        await fetchBridgeState();
        return;
      }
      if (id === 'refresh' || id === 'generate') {
        await fetchBridgeState();
      }
    },

    onItemClick(_input: XimePanelItemClickEvent): void {
      // 点选候选条目由 Xime 宿主直接上屏/替换选区
    },
  },
});

export default plugin;

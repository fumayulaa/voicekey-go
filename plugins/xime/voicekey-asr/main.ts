// VoiceKey 本地回环流式语音识别插件（Xime v3.8.1 TypeScript .xipk）
//
// 协议约定（ws://127.0.0.1:18766/v1/ws）：
//   - 握手 Header 强制携带 X-VoiceKey-Token（防止同机其他 App 越权调用）
//   - ws.onOpen 发送 {"type":"start","profile_id":"...","session_id":"..."}
//   - 音频帧直推裸 16kHz / 16bit / mono PCM 二进制帧（严禁本机回环二次 gzip）
//   - 服务端流式返回 partial / candidates / final / error / done JSON 文本帧

const DEFAULT_ENDPOINT = 'ws://127.0.0.1:18766/v1/ws';
const KEY_TOKEN = 'token';
const KEY_ENDPOINT = 'endpoint';
const KEY_PROFILE_ID = 'profileId';

const PROFILE_OPTIONS = [
  '跟随当前配置|',
  '双路隐私主力 (privacy_dual)|privacy_dual',
  '极速单路千问 (fast_qwen)|fast_qwen',
  '强脱敏双路 (high_privacy_strong)|high_privacy_strong',
  '双路识别+润色 (polish_dual)|polish_dual',
];

let sessionId = '';
let audioReady = false;
let stopPending = false;
let prebuffer: Uint8Array[] = [];
const MAX_PREBUFFER_FRAMES = 300;

function getToken(): string {
  return (host.config.get(KEY_TOKEN) || '').trim();
}

function getEndpoint(): string {
  const raw = (host.config.get(KEY_ENDPOINT) || '').trim();
  return raw !== '' ? raw : DEFAULT_ENDPOINT;
}

function getProfileOverride(): string {
  const raw = (host.config.get(KEY_PROFILE_ID) || '').trim();
  if (raw === '跟随当前配置' || raw === '') return '';
  const pipe = raw.indexOf('|');
  return pipe >= 0 ? raw.substring(pipe + 1).trim() : raw;
}

function isLoopbackEndpoint(url: string): boolean {
  return (
    url.indexOf('ws://127.0.0.1') === 0 ||
    url.indexOf('ws://localhost') === 0 ||
    url.indexOf('wss://127.0.0.1') === 0 ||
    url.indexOf('wss://localhost') === 0
  );
}

function resetState(): void {
  sessionId = '';
  audioReady = false;
  stopPending = false;
  prebuffer = [];
}

function isConfigured(): boolean {
  const tok = getToken();
  if (tok === '') return false;
  return isLoopbackEndpoint(getEndpoint());
}

function getSettingsSchema(): XimeUiNode[] {
  return [
    {
      key: KEY_TOKEN,
      label: '本机回环 Token',
      type: 'secret',
      required: true,
      placeholder: '在 VoiceKey App 首页点击“复制本机回环 Token”粘贴至此',
      helpText: '必填：用于 127.0.0.1 本地 WS 强鉴权，防止同机其他应用越权调用',
    },
    {
      key: KEY_ENDPOINT,
      label: '回环 WebSocket 地址',
      type: 'text',
      defaultValue: DEFAULT_ENDPOINT,
      placeholder: DEFAULT_ENDPOINT,
      helpText: '仅允许本机 127.0.0.1 回环地址，直推裸 16kHz PCM 无二次 gzip',
    },
    {
      key: KEY_PROFILE_ID,
      label: '识别配置覆盖（可选）',
      type: 'select',
      defaultValue: '',
      options: PROFILE_OPTIONS,
      helpText: '留空则自动跟随 VoiceKey 面板当前选中的 Profile',
    },
  ];
}

async function configure(): Promise<boolean> {
  return true;
}

async function start(): Promise<boolean> {
  const tok = getToken();
  if (tok === '') {
    host.asr.emitError('未配置 VoiceKey 回环 Token，请在插件设置中填写');
    return false;
  }
  const url = getEndpoint();
  if (!isLoopbackEndpoint(url)) {
    host.asr.emitError('仅允许连接本机 127.0.0.1 回环地址');
    return false;
  }

  sessionId = host.uuid();
  audioReady = false;
  stopPending = false;
  prebuffer = [];

  try {
    await host.ws.connect(url, {
      'X-VoiceKey-Token': tok,
    });
  } catch (e) {
    resetState();
    host.asr.emitError('连接 VoiceKey 本地桥接失败: ' + ((e as Error).message || '请确认 VoiceKey 后台已启动'));
    return false;
  }
  return true;
}

async function sendStartCmd(): Promise<void> {
  if (sessionId === '') return;
  try {
    await host.ws.sendText(
      JSON.stringify({
        type: 'start',
        session_id: sessionId,
        profile_id: getProfileOverride(),
      }),
    );
  } catch (e) {
    host.asr.emitError((e as Error).message || '发送 start 失败');
  }
}

async function sendStopCmd(): Promise<void> {
  try {
    await host.ws.sendText(JSON.stringify({ type: 'stop' }));
  } catch (e) {
    host.asr.emitError((e as Error).message || '发送 stop 失败');
  }
}

async function flushPrebuffer(): Promise<void> {
  const queued = prebuffer;
  prebuffer = [];
  for (const frame of queued) {
    try {
      await host.ws.sendBinary(frame);
    } catch (e) {
      host.asr.emitError((e as Error).message || '补发音频帧失败');
      return;
    }
  }
}

async function onWsOpen(): Promise<void> {
  await sendStartCmd();
}

async function onWsMessage(text: string): Promise<void> {
  let msg: Record<string, unknown> | null = null;
  try {
    msg = JSON.parse(text) as Record<string, unknown>;
  } catch (_e) {
    return;
  }
  if (msg === null || typeof msg !== 'object') return;
  const msgType = typeof msg.type === 'string' ? msg.type : '';

  if (msgType === 'started') {
    audioReady = true;
    host.asr.emitState(1);
    await flushPrebuffer();
    if (stopPending) {
      stopPending = false;
      await sendStopCmd();
    }
  } else if (msgType === 'partial') {
    const t = typeof msg.text === 'string' ? msg.text : '';
    if (t !== '') {
      host.asr.emitPartial(t);
    }
  } else if (msgType === 'final') {
    const t = typeof msg.text === 'string' ? msg.text : '';
    if (t !== '') {
      host.asr.emitFinal(t);
    }
  } else if (msgType === 'done') {
    await host.ws.close();
  } else if (msgType === 'error') {
    const m = typeof msg.message === 'string' ? msg.message : 'VoiceKey 识别失败';
    host.asr.emitError(m);
    await host.ws.close();
  }
}

function onWsError(msg: string): void {
  host.asr.emitError(msg || 'VoiceKey 本地桥接连接异常');
  resetState();
}

function onWsClose(): void {
  resetState();
}

async function feed(pcm: Uint8Array): Promise<void> {
  if (!pcm || pcm.byteLength === 0) return;
  if (audioReady) {
    try {
      await host.ws.sendBinary(pcm);
    } catch (e) {
      host.asr.emitError((e as Error).message || '发送 PCM 失败');
    }
  } else {
    prebuffer.push(pcm);
    if (prebuffer.length > MAX_PREBUFFER_FRAMES) {
      prebuffer.shift();
    }
  }
}

async function stop(): Promise<void> {
  if (sessionId === '') return;
  host.asr.emitState(2);
  if (!audioReady && host.ws.getState() !== 3) {
    stopPending = true;
    return;
  }
  await sendStopCmd();
}

async function cancel(): Promise<void> {
  if (host.ws.getState() === 1) {
    try {
      await host.ws.sendText(JSON.stringify({ type: 'cancel' }));
    } catch (_e) {
      // ignore cancel send failure on closing socket
    }
  }
  await host.ws.close();
  resetState();
}

const plugin = definePlugin({
  speech: {
    isConfigured,
    configure,
    feed,
    start,
    stop,
    cancel,
  },
  settings: {
    schema: getSettingsSchema,
  },
  ws: {
    onOpen: onWsOpen,
    onMessage: onWsMessage,
    onError: onWsError,
    onClose: onWsClose,
  },
});

export default plugin;

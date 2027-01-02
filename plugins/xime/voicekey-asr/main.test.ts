const plugin = (globalThis as any).plugin as Record<string, any>;

const DEFAULT_WS_URL = 'ws://127.0.0.1:18766/v1/ws';

test('未配置 Token 或非回环地址时不就绪', () => {
  assert.equal(plugin.speech.isConfigured(), false);

  __ximeMock.setConfig('token', 'secret-token-1234567890abcdef');
  assert.equal(plugin.speech.isConfigured(), true);

  __ximeMock.setConfig('endpoint', 'ws://192.168.1.9:18766/v1/ws');
  assert.equal(plugin.speech.isConfigured(), false);
});

test('握手前缓冲原始 PCM，收到 started 后零 gzip 直推并按序收尾出字', async () => {
  __ximeMock.setConfig('token', 'tok-test-abcdef1234567890');
  __ximeMock.setConfig('endpoint', DEFAULT_WS_URL);
  __ximeMock.setConfig('profileId', 'privacy_dual');
  __ximeMock.addWs(DEFAULT_WS_URL);

  const ok = await plugin.speech.start();
  assert.equal(ok, true, 'start 应成功');

  // 握手尚未就绪时先送入一帧裸 PCM，再提前调用 stop
  const frame1 = new Uint8Array([1, 2, 3, 4, 5, 6]);
  await plugin.speech.feed(frame1);
  await plugin.speech.stop();

  // onOpen 应发送 start 指令
  await plugin.ws.onOpen();
  const sentBeforeStarted = __ximeMock.sentWs;
  assert.equal(sentBeforeStarted.length, 1);
  assert.equal(sentBeforeStarted[0].type, 'text');
  const startPayload = JSON.parse(sentBeforeStarted[0].text || '{}');
  assert.equal(startPayload.type, 'start');
  assert.equal(startPayload.profile_id, 'privacy_dual');

  // 收到 started：先冲刷裸 PCM 二进制帧，再补发 stop 指令
  await plugin.ws.onMessage(JSON.stringify({ type: 'started', session_id: 's1', profile_id: 'privacy_dual' }));
  const sentAfterStarted = __ximeMock.sentWs;
  assert.equal(sentAfterStarted.length, 3, '应依次发送 start + binary PCM + stop');
  assert.equal(sentAfterStarted[1].type, 'binary');
  assert.equal(sentAfterStarted[1].data.byteLength, 6);
  assert.equal(sentAfterStarted[1].data[0], 1);
  assert.equal(sentAfterStarted[2].type, 'text');
  assert.equal(JSON.parse(sentAfterStarted[2].text || '{}').type, 'stop');

  // 接收 partial 与 final，校验 host.asr 事件上报
  await plugin.ws.onMessage(JSON.stringify({ type: 'partial', provider: 'qwen', text: '你好' }));
  await plugin.ws.onMessage(JSON.stringify({ type: 'final', provider: 'doubao', text: '你好世界。', latency_ms: 516 }));
  await plugin.ws.onMessage(JSON.stringify({ type: 'done' }));

  const partials = __ximeMock.asrEvents.filter((e: any) => e.type === 'partial');
  const finals = __ximeMock.asrEvents.filter((e: any) => e.type === 'final');
  assert.equal(partials.length, 1);
  assert.equal(partials[0].text, '你好');
  assert.equal(finals.length, 1);
  assert.equal(finals[0].text, '你好世界。');
});

test('服务端返回错误时上报 asr error', async () => {
  __ximeMock.setConfig('token', 'tok-test-abcdef1234567890');
  __ximeMock.addWs(DEFAULT_WS_URL);
  await plugin.speech.start();
  await plugin.ws.onMessage(JSON.stringify({ type: 'error', message: 'unauthorized' }));
  const errs = __ximeMock.asrEvents.filter((e: any) => e.type === 'error');
  assert.equal(errs.length, 1);
  assert.equal(errs[0].message, 'unauthorized');
});

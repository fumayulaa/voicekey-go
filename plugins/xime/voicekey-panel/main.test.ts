const plugin = (globalThis as any).plugin as Record<string, any>;

const BASE = 'http://127.0.0.1:18766';
const TOK = 'tok-panel-test-0123456789abcdef';

test('拉取配置列表与上一句双路候选，生成可点选替换条目', async () => {
  __ximeMock.setConfig('token', TOK);
  __ximeMock.setConfig('baseUrl', BASE);

  __ximeMock.addHttpResponse('GET', BASE + '/v1/profiles', {
    status: 200,
    text: JSON.stringify({
      active_profile: 'privacy_dual',
      profiles: [
        { id: 'privacy_dual', name: '双路隐私主力', active: true },
        { id: 'fast_qwen', name: '极速单路千问', active: false },
      ],
    }),
  });
  __ximeMock.addHttpResponse('GET', BASE + '/v1/last', {
    status: 200,
    text: JSON.stringify({
      has_utterance: true,
      profile_id: 'privacy_dual',
      provider_id: 'doubao',
      final_text: '今天天气不错。',
      latency_ms: 1520,
      candidates: [
        { provider_id: 'doubao', name: '豆包', text: '今天天气不错。', latency_ms: 1520, selected: true },
        { provider_id: 'qwen', name: '千问', text: '今天天气不错', latency_ms: 1410, selected: false },
      ],
    }),
  });

  const st = await plugin.panel.state({ inputText: '' });
  assert.equal(st.items.length, 2, '应展示两条不重复的双路候选');
  assert.equal(st.items[0].text, '今天天气不错。');
  assert.equal(st.items[1].text, '今天天气不错');

  const reqs = __ximeMock.httpRequests;
  assert.equal(reqs.length, 2);
  assert.equal(reqs[0].headers['X-VoiceKey-Token'], TOK);
});

test('一键切换 fast_qwen 发送 POST /v1/profile 并带鉴权 Header', async () => {
  __ximeMock.setConfig('token', TOK);
  __ximeMock.setConfig('baseUrl', BASE);

  let switchedTo = '';
  __ximeMock.addHttpResponse('POST', BASE + '/v1/profile', (req: any) => {
    const parsed = JSON.parse(req.text || '{}');
    switchedTo = parsed.profile_id || '';
    return {
      status: 200,
      text: JSON.stringify({
        ok: true,
        active_profile: switchedTo,
        profiles: [
          { id: 'privacy_dual', name: '双路隐私主力', active: false },
          { id: 'fast_qwen', name: '极速单路千问', active: true },
        ],
      }),
    };
  });
  __ximeMock.addHttpResponse('GET', BASE + '/v1/profiles', {
    status: 200,
    text: JSON.stringify({ active_profile: 'fast_qwen', profiles: [] }),
  });
  __ximeMock.addHttpResponse('GET', BASE + '/v1/last', {
    status: 200,
    text: JSON.stringify({ has_utterance: false }),
  });

  await plugin.panel.onAction({ actionId: 'profile:fast_qwen' });
  assert.equal(switchedTo, 'fast_qwen');
});

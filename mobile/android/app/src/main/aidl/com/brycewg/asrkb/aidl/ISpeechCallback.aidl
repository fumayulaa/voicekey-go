package com.brycewg.asrkb.aidl;

interface ISpeechCallback {
    void onState(int sessionId, int state, String message);
    void onPartial(int sessionId, String text);
    void onFinal(int sessionId, String text);
    void onError(int sessionId, int code, String message);
    void onAmplitude(int sessionId, float amplitude);
}

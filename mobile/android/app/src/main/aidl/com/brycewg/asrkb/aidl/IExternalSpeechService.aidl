package com.brycewg.asrkb.aidl;

import com.brycewg.asrkb.aidl.SpeechConfig;
import com.brycewg.asrkb.aidl.ISpeechCallback;

interface IExternalSpeechService {
    int startSession(in SpeechConfig config, ISpeechCallback callback);
    void stopSession(int sessionId);
    void cancelSession(int sessionId);
    boolean isRecording(int sessionId);
    boolean isAnyRecording();
    String getVersion();

    int startPcmSession(in SpeechConfig config, ISpeechCallback callback);
    void writePcm(int sessionId, in byte[] pcm, int sampleRate, int channels);
    void finishPcm(int sessionId);
    int getInputRequirements(int sessionId);
    boolean setInputContext(
        int sessionId,
        long generation,
        int inputType,
        int imeOptions,
        String beforeCursor,
        String afterCursor
    );
    boolean reportEdit(
        int sessionId,
        long generation,
        String beforeCursor,
        String afterCursor,
        String reason
    );
}

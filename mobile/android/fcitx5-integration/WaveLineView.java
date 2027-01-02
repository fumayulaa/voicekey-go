package jaygoo.widget.wlv;

import android.content.Context;
import android.content.SharedPreferences;
import android.content.res.Configuration;
import android.graphics.Canvas;
import android.graphics.Color;
import android.graphics.Paint;
import android.graphics.Path;
import android.graphics.RectF;
import android.graphics.Typeface;
import android.os.SystemClock;
import android.view.View;

/**
 * ColorOS system-customized IME (SogouOEM) aligned VoiceKey inline overlay.
 *
 * Drop-in ABI-compatible replacement for jaygoo.widget.wlv.WaveLineView inside
 * fcitx5-android-bibi-keyboard's KeyboardWindow.voiceOverlay:
 *  - Soft ColorOS surface background (auto Light/Dark)
 *  - Centered crisp Chinese title + dynamic hold/tap-to-stop subtitle
 *  - 39 symmetrical ColorOS blue rounded-pill equalizer bars with Gaussian envelope
 *  - Signature bottom curved dome arc + minimalist vector microphone icon & breathing halo
 *  - Pure hardware-accelerated Canvas View (zero SurfaceView flicker, zero background thread)
 */
public final class WaveLineView extends View {
    // Public fields preserved for R8-inlined callers in fcitx5-bibi bytecode.
    public float[] samplingX;
    public boolean isStartAnim;

    private static final int BAR_COUNT = 39;
    private static final String PREFS_NAME = "org.fcitx.fcitx5.android_preferences";
    private static final String KEY_TAP_TO_STOP = "voice_input_tap_to_stop";

    private final Paint bgPaint = new Paint(Paint.ANTI_ALIAS_FLAG);
    private final Paint borderPaint = new Paint(Paint.ANTI_ALIAS_FLAG);
    private final Paint titlePaint = new Paint(Paint.ANTI_ALIAS_FLAG);
    private final Paint subPaint = new Paint(Paint.ANTI_ALIAS_FLAG);
    private final Paint barPaint = new Paint(Paint.ANTI_ALIAS_FLAG);
    private final Paint domePaint = new Paint(Paint.ANTI_ALIAS_FLAG);
    private final Paint domeRimPaint = new Paint(Paint.ANTI_ALIAS_FLAG);
    private final Paint haloPaint = new Paint(Paint.ANTI_ALIAS_FLAG);
    private final Paint micFillPaint = new Paint(Paint.ANTI_ALIAS_FLAG);
    private final Paint micStrokePaint = new Paint(Paint.ANTI_ALIAS_FLAG);

    private final Path domePath = new Path();
    private final Path domeRimPath = new Path();
    private final RectF tmpRect = new RectF();
    private final float[] barLevels = new float[BAR_COUNT];

    private int accentColor = 0xFF2563EB;
    private volatile float targetNorm = 0f;
    private float smoothNorm = 0f;
    private float phase = 0f;
    private long lastFrameMs = 0L;
    private boolean running = false;
    private boolean tapToStop = false;

    public WaveLineView(Context context) {
        super(context);
        setWillNotDraw(false);
        setClickable(false);
        setFocusable(false);

        titlePaint.setTextAlign(Paint.Align.CENTER);
        titlePaint.setTypeface(Typeface.create(Typeface.DEFAULT, Typeface.BOLD));

        subPaint.setTextAlign(Paint.Align.CENTER);
        subPaint.setTypeface(Typeface.DEFAULT);

        barPaint.setStyle(Paint.Style.FILL);
        domePaint.setStyle(Paint.Style.FILL);

        domeRimPaint.setStyle(Paint.Style.STROKE);
        domeRimPaint.setStrokeWidth(dp(1f));

        borderPaint.setStyle(Paint.Style.STROKE);
        borderPaint.setStrokeWidth(dp(0.8f));

        haloPaint.setStyle(Paint.Style.FILL);

        micFillPaint.setStyle(Paint.Style.FILL);
        micStrokePaint.setStyle(Paint.Style.STROKE);
        micStrokePaint.setStrokeCap(Paint.Cap.ROUND);
        micStrokePaint.setStrokeJoin(Paint.Join.ROUND);

        refreshPrefs();
    }

    private float dp(float v) {
        return v * getResources().getDisplayMetrics().density;
    }

    private float sp(float v) {
        return v * getResources().getDisplayMetrics().scaledDensity;
    }

    private boolean isDarkMode() {
        int mode = getResources().getConfiguration().uiMode & Configuration.UI_MODE_NIGHT_MASK;
        return mode == Configuration.UI_MODE_NIGHT_YES;
    }

    private void refreshPrefs() {
        try {
            SharedPreferences sp = getContext().getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE);
            tapToStop = sp.getBoolean(KEY_TAP_TO_STOP, false);
        } catch (Throwable ignored) {
            tapToStop = false;
        }
    }

    public void setBackGroundColor(int color) {
        // Ignored intentionally so the overlay preserves ColorOS soft grey / obsidian palette.
    }

    public void setLineColor(int color) {
        // Keep ColorOS signature vibrant blue unless dark mode needs brighter tint.
        accentColor = isDarkMode() ? 0xFF3B82F6 : 0xFF2563EB;
        postInvalidateOnAnimation();
    }

    public void setSensibility(int sensibility) {
        // Preserved for ABI compatibility.
    }

    public void setMoveSpeed(float speed) {
        // Preserved for ABI compatibility.
    }

    public void setVolume(int volume) {
        float clamped = Math.max(0, Math.min(100, volume)) / 100f;
        // Boost low-to-medium voice smoothly so equalizer bars feel lively & responsive.
        targetNorm = (float) Math.pow(clamped, 0.72);
        if (!running && isStartAnim) {
            startThread();
        } else {
            postInvalidateOnAnimation();
        }
    }

    public void startThread() {
        refreshPrefs();
        isStartAnim = true;
        running = true;
        lastFrameMs = SystemClock.uptimeMillis();
        postInvalidateOnAnimation();
    }

    public void stopAnim() {
        isStartAnim = false;
        running = false;
        targetNorm = 0f;
        postInvalidateOnAnimation();
    }

    @Override
    public void onWindowFocusChanged(boolean hasWindowFocus) {
        super.onWindowFocusChanged(hasWindowFocus);
        if (hasWindowFocus && isStartAnim) {
            running = true;
            lastFrameMs = SystemClock.uptimeMillis();
            postInvalidateOnAnimation();
        }
    }

    @Override
    protected void onDetachedFromWindow() {
        running = false;
        isStartAnim = false;
        super.onDetachedFromWindow();
    }

    @Override
    protected void onDraw(Canvas canvas) {
        super.onDraw(canvas);
        int w = getWidth();
        int h = getHeight();
        if (w <= 0 || h <= 0) return;

        boolean dark = isDarkMode();
        int bgColor = dark ? 0xFF1A1D24 : 0xFFE6E8EC;
        int topLineColor = dark ? 0xFF2A303C : 0xFFD6DAE2;
        int titleColor = dark ? 0xFFF3F4F6 : 0xFF111827;
        int subColor = dark ? 0xFF9CA3AF : 0xFF6B7280;
        int domeColor = dark ? 0xFF242934 : 0xFFF4F5F7;
        int domeRimColor = dark ? 0x44FFFFFF : 0xAAFFFFFF;
        int blue = dark ? 0xFF3B82F6 : 0xFF2563EB;
        int micIdle = dark ? 0xFF6B7280 : 0xFFBCC2CC;

        // 1. Background surface + subtle top divider
        bgPaint.setColor(bgColor);
        canvas.drawRect(0f, 0f, w, h, bgPaint);
        borderPaint.setColor(topLineColor);
        canvas.drawLine(0f, dp(0.5f), w, dp(0.5f), borderPaint);

        // 2. Step physics
        long now = SystemClock.uptimeMillis();
        float dt = lastFrameMs == 0L ? 0.016f : Math.min(0.05f, Math.max(0.008f, (now - lastFrameMs) / 1000f));
        lastFrameMs = now;

        float effTarget = running ? Math.max(0.08f, targetNorm) : 0f;
        float lerpRate = effTarget > smoothNorm ? 0.34f : 0.14f;
        smoothNorm += (effTarget - smoothNorm) * lerpRate;
        phase += dt * (4.8f + smoothNorm * 4.5f);

        // 3. Top Header: Title + Subtitle (aligned to ColorOS SogouOEM proportions)
        float cx = w * 0.5f;
        titlePaint.setColor(titleColor);
        titlePaint.setTextSize(sp(18.5f));
        float titleY = h * 0.18f;
        canvas.drawText("语音转文字（双路隐私）", cx, titleY, titlePaint);

        subPaint.setColor(subColor);
        subPaint.setTextSize(sp(12.5f));
        String hint = tapToStop
                ? "轻点空格结束 · 声纹脱敏已开启"
                : "松手结束 · 声纹脱敏已开启";
        canvas.drawText(hint, cx, titleY + dp(24f), subPaint);

        // 4. Center 39-bar symmetrical ColorOS blue dot/pill equalizer
        float eqCenterY = h * 0.50f;
        float totalSpan = w * 0.78f;
        float startX = (w - totalSpan) * 0.5f;
        float stepX = totalSpan / (BAR_COUNT - 1);
        float barW = dp(3.2f);
        float barRadius = barW * 0.5f;
        float minBarH = barW; // crisp circular dots at silence
        float maxBarH = Math.min(dp(36f), h * 0.20f);
        float halfIdx = (BAR_COUNT - 1) * 0.5f;

        for (int i = 0; i < BAR_COUNT; i++) {
            float d = (i - halfIdx) / halfIdx; // -1..1
            // Gaussian bell envelope peaking cleanly at the center like ColorOS OEM IME
            float env = (float) Math.exp(-(d * d) / 0.19f);
            float wave1 = 0.5f + 0.5f * (float) Math.sin(phase + i * 0.52f);
            float wave2 = 0.5f + 0.5f * (float) Math.sin(phase * 1.65f - i * 0.87f);
            float wave = 0.58f * wave1 + 0.42f * wave2;

            // Subtle breathing motion even on low level; vivid bars during speech
            float desired = running
                    ? env * (0.04f + smoothNorm * (0.28f + 0.72f * wave))
                    : 0f;
            float prev = barLevels[i];
            barLevels[i] = prev + (desired - prev) * (desired > prev ? 0.42f : 0.20f);

            float bh = minBarH + barLevels[i] * (maxBarH - minBarH);
            float bx = startX + i * stepX;

            // Subtle center-bright, edge-soft blue alpha matching ColorOS
            int alpha = (int) (255 * (0.62f + 0.38f * Math.max(env, barLevels[i])));
            barPaint.setColor((blue & 0x00FFFFFF) | (Math.min(255, Math.max(120, alpha)) << 24));
            tmpRect.set(bx - barRadius, eqCenterY - bh * 0.5f, bx + barRadius, eqCenterY + bh * 0.5f);
            canvas.drawRoundRect(tmpRect, barRadius, barRadius, barPaint);
        }

        // 5. Bottom soft curved dome arc (ColorOS signature bottom hold zone)
        float domeEdgeY = h * 0.87f;
        float domeApexY = h * 0.64f;
        domePath.reset();
        domePath.moveTo(0f, domeEdgeY);
        domePath.quadTo(cx, domeApexY, w, domeEdgeY);
        domePath.lineTo(w, h);
        domePath.lineTo(0f, h);
        domePath.close();
        domePaint.setColor(domeColor);
        canvas.drawPath(domePath, domePaint);

        domeRimPath.reset();
        domeRimPath.moveTo(0f, domeEdgeY);
        domeRimPath.quadTo(cx, domeApexY, w, domeEdgeY);
        domeRimPaint.setColor(domeRimColor);
        canvas.drawPath(domeRimPath, domeRimPaint);

        // 6. Centered minimalist vector microphone icon + gentle amplitude halo inside dome
        float micCy = h * 0.845f;
        if (running && smoothNorm > 0.05f) {
            float haloR = dp(22f) + smoothNorm * dp(11f);
            int haloAlpha = (int) (18 + smoothNorm * 28);
            haloPaint.setColor((blue & 0x00FFFFFF) | (haloAlpha << 24));
            canvas.drawCircle(cx, micCy, haloR, haloPaint);
        }

        // Blend mic tint smoothly between calm grey and subtle blue on active speech
        int micColor = running && smoothNorm > 0.18f ? blendColor(micIdle, blue, Math.min(0.65f, smoothNorm)) : micIdle;
        drawMicIcon(canvas, cx, micCy, dp(1f), micColor);

        if (running || smoothNorm > 0.01f) {
            postInvalidateOnAnimation();
        }
    }

    private void drawMicIcon(Canvas canvas, float cx, float cy, float unit, int color) {
        micFillPaint.setColor(color);
        micStrokePaint.setColor(color);
        micStrokePaint.setStrokeWidth(2.1f * unit);

        // Capsule body
        float capW = 8.4f * unit;
        float capH = 14.0f * unit;
        float capTop = cy - 10.5f * unit;
        tmpRect.set(cx - capW * 0.5f, capTop, cx + capW * 0.5f, capTop + capH);
        canvas.drawRoundRect(tmpRect, capW * 0.5f, capW * 0.5f, micFillPaint);

        // Cradle U-arc
        float arcR = 7.4f * unit;
        float arcCy = capTop + capH - 4.2f * unit;
        tmpRect.set(cx - arcR, arcCy - arcR, cx + arcR, arcCy + arcR);
        canvas.drawArc(tmpRect, 12f, 156f, false, micStrokePaint);

        // Stem + base
        float stemTop = arcCy + arcR;
        float stemBot = stemTop + 4.2f * unit;
        canvas.drawLine(cx, stemTop, cx, stemBot, micStrokePaint);
        canvas.drawLine(cx - 4.2f * unit, stemBot, cx + 4.2f * unit, stemBot, micStrokePaint);
    }

    private static int blendColor(int c1, int c2, float t) {
        float inv = 1f - t;
        int r = (int) (Color.red(c1) * inv + Color.red(c2) * t);
        int g = (int) (Color.green(c1) * inv + Color.green(c2) * t);
        int b = (int) (Color.blue(c1) * inv + Color.blue(c2) * t);
        return Color.rgb(r, g, b);
    }
}

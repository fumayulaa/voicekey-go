package com.voicekey.android.core

import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test

class VkCoreParserTest {
    @Test
    fun parseProfilesSummary() {
        val raw = """
            [
              {"id":"privacy_dual","name":"双路隐私主力","description":"desc","tags":["default","dual"],"active":true},
              {"id":"fast_qwen","name":"极速单路","tags":["fast"],"active":false}
            ]
        """.trimIndent()
        val list = VkCorePayloadParser.parseProfiles(raw)
        assertEquals(2, list.size)
        assertEquals("privacy_dual", list[0].id)
        assertTrue(list[0].active)
        assertEquals(listOf("default", "dual"), list[0].tags)
    }

    @Test
    fun parseCandidateSnapshot() {
        val raw = """
            {
              "final": true,
              "candidates": [
                {"provider_id":"doubao","name":"doubao","text":"测试安卓版","latency_ms":680,"selected":true},
                {"provider_id":"qwen","name":"qwen","text":"测试安卓板","latency_ms":340,"selected":false}
              ]
            }
        """.trimIndent()
        val snap = VkCorePayloadParser.parseCandidates(raw)
        assertTrue(snap.final)
        assertEquals(2, snap.candidates.size)
        assertEquals("doubao", snap.candidates[0].providerId)
        assertTrue(snap.candidates[0].selected)
        assertEquals(340L, snap.candidates[1].latencyMs)
    }
}

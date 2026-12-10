package com.example.abr02.app

import org.junit.jupiter.api.Assertions.assertTrue
import org.junit.jupiter.api.Test

class AppMainTest {
    @Test
    fun `renders deterministic summary`() {
        val rendered = AppMain.render("ci")
        assertTrue(rendered.contains("hello:ci:rev=1"))
        assertTrue(rendered.contains("ci:total=1395"))
    }
}

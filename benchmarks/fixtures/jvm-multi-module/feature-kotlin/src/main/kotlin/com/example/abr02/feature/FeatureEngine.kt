package com.example.abr02.feature

import com.example.abr02.core.CoreRegistry
import com.example.abr02.core.GreetingFormatter

object FeatureEngine {
    const val FEATURE_VERSION: String = "v1"

    fun computeSummary(name: String, revision: Int): String {
        val greeting = GreetingFormatter.format(name, revision)
        val keys = CoreRegistry.defaultKeys().size
        return "$FEATURE_VERSION|$greeting|keys=$keys|sum=${GreetingFormatter.checksum(greeting)}"
    }
}

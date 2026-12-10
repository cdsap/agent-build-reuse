package com.example.abr02.app

import com.example.abr02.feature.FeatureEngine
import com.example.abr02.feature.FeaturePipeline

object AppMain {
    fun render(target: String = "ci"): String {
        val summary = FeatureEngine.computeSummary(target, 1)
        val pipeline = FeaturePipeline().evaluate(target)
        return "$summary::$pipeline"
    }
}

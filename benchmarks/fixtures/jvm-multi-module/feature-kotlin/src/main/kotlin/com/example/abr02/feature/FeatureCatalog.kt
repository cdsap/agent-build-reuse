package com.example.abr02.feature

/**
 * Additional Kotlin compilation units so Kotlin incremental vs full compilation is observable.
 */
data class FeatureMetric(val name: String, val weight: Int, val tag: String)

object FeatureCatalog {
    fun all(): List<FeatureMetric> = (1..30).map { idx ->
        FeatureMetric(name = "metric-$idx", weight = idx * 3, tag = "group-${idx % 5}")
    }

    fun totalWeight(): Int = all().sumOf { it.weight }
}

class FeaturePipeline {
    fun evaluate(label: String): String {
        val total = FeatureCatalog.totalWeight()
        return "$label:total=$total"
    }
}

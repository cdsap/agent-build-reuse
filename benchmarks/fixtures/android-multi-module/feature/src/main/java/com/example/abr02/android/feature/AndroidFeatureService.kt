package com.example.abr02.android.feature

import com.example.abr02.android.core.AndroidCoreModel

object AndroidFeatureService {
    const val VERSION: String = "v1"

    fun banner(label: String): String = "$VERSION::${AndroidCoreModel.describe(label, 1)}"
}

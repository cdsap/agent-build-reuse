package com.example.abr02.android.app

import android.app.Activity
import android.os.Bundle
import com.example.abr02.android.feature.AndroidFeatureService

class MainActivity : Activity() {
    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        title = AndroidFeatureService.banner("app")
    }
}

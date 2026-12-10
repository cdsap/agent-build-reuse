import org.gradle.api.DefaultTask
import org.gradle.api.file.ConfigurableFileCollection
import org.gradle.api.file.RegularFileProperty
import org.gradle.api.tasks.InputFiles
import org.gradle.api.tasks.LocalState
import org.gradle.api.tasks.OutputFile
import org.gradle.api.tasks.PathSensitive
import org.gradle.api.tasks.PathSensitivity
import org.gradle.api.tasks.TaskAction
import org.gradle.work.DisableCachingByDefault
import java.security.MessageDigest

plugins {
    id("com.android.library")
    id("org.jetbrains.kotlin.android")
}

android {
    namespace = "com.example.abr02.android.feature"
    compileSdk = 35

    defaultConfig {
        minSdk = 24
    }

    compileOptions {
        sourceCompatibility = JavaVersion.VERSION_17
        targetCompatibility = JavaVersion.VERSION_17
    }
    kotlinOptions {
        jvmTarget = "17"
    }
}

dependencies {
    api(project(":core"))
}

@DisableCachingByDefault(because = "Intentional ABR-02 non-cacheable up-to-date Android benchmark task")
abstract class GenerateAndroidFeatureManifestTask : DefaultTask() {
    @get:InputFiles
    @get:PathSensitive(PathSensitivity.RELATIVE)
    abstract val sourceFiles: ConfigurableFileCollection

    @get:OutputFile
    abstract val manifestFile: RegularFileProperty

    @TaskAction
    fun generate() {
        val md = MessageDigest.getInstance("SHA-256")
        val lines = sourceFiles.files
            .filter { it.isFile }
            .sortedBy { it.name }
            .map { file ->
                val bytes = file.readBytes()
                md.update(file.name.toByteArray())
                md.update(bytes)
                "${file.name}=${MessageDigest.getInstance("SHA-256").digest(bytes).joinToString("") { "%02x".format(it) }}"
            }
        val combined = md.digest().joinToString("") { "%02x".format(it) }
        val out = manifestFile.get().asFile
        out.parentFile.mkdirs()
        out.writeText((lines + "COMBINED=$combined").joinToString("\n") + "\n")
    }
}

@DisableCachingByDefault(because = "Uses @LocalState to simulate Android incremental local state")
abstract class UpdateAndroidLocalIndexTask : DefaultTask() {
    @get:InputFiles
    @get:PathSensitive(PathSensitivity.RELATIVE)
    abstract val manifestFiles: ConfigurableFileCollection

    @get:LocalState
    abstract val localIndexDb: RegularFileProperty

    @get:OutputFile
    abstract val indexReport: RegularFileProperty

    @TaskAction
    fun update() {
        val db = localIndexDb.get().asFile
        db.parentFile.mkdirs()
        val warm = db.exists() && db.length() > 0
        val lines = manifestFiles.files.filter { it.isFile }.sortedBy { it.name }.flatMap { it.readLines() }
        val digest = MessageDigest.getInstance("SHA-256")
            .digest(lines.joinToString("\n").toByteArray())
            .joinToString("") { "%02x".format(it) }
        db.writeText("android_index_v1:$digest:${lines.size}\n")
        val out = indexReport.get().asFile
        out.parentFile.mkdirs()
        out.writeText("entries=${lines.size}\ndigest=$digest\n")
        logger.lifecycle("ABR02_LOCAL_STATE_TASK warmLocalState=$warm digest=$digest")
    }
}

val generateManifest = tasks.register<GenerateAndroidFeatureManifestTask>("generateAndroidFeatureManifest") {
    sourceFiles.from(fileTree("src/main/java"))
    manifestFile.set(layout.buildDirectory.file("generated/abr02/android-feature-manifest.txt"))
}

val updateLocalIndex = tasks.register<UpdateAndroidLocalIndexTask>("updateAndroidLocalIndex") {
    manifestFiles.from(generateManifest.flatMap { it.manifestFile })
    localIndexDb.set(layout.buildDirectory.file("local-state/android-index.db"))
    indexReport.set(layout.buildDirectory.file("generated/abr02/android-index-report.txt"))
}

tasks.matching { it.name == "assembleDebug" }.configureEach {
    dependsOn(generateManifest, updateLocalIndex)
}

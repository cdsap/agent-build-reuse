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
    kotlin("jvm")
}

java {
    toolchain {
        languageVersion.set(JavaLanguageVersion.of(17))
    }
}

dependencies {
    api(project(":core-java"))
}

/**
 * Deterministic, intentionally non-cacheable but UP-TO-DATE-capable task.
 * Represents build steps that remote build cache cannot avoid, while transferred execution history might.
 */
@DisableCachingByDefault(because = "Intentional ABR-02 non-cacheable up-to-date benchmark task")
abstract class GenerateFeatureManifestTask : DefaultTask() {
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
                val fileHash = MessageDigest.getInstance("SHA-256").digest(bytes)
                    .joinToString("") { "%02x".format(it) }
                "${file.name}=$fileHash"
            }
        val combined = md.digest().joinToString("") { "%02x".format(it) }
        val out = manifestFile.get().asFile
        out.parentFile.mkdirs()
        out.writeText((lines + "COMBINED=$combined").joinToString("\n") + "\n")
    }
}

/**
 * Deterministic task with @LocalState (never stored in remote build cache).
 */
@DisableCachingByDefault(because = "Uses @LocalState to simulate local incremental state")
abstract class UpdateLocalFeatureIndexTask : DefaultTask() {
    @get:InputFiles
    @get:PathSensitive(PathSensitivity.RELATIVE)
    abstract val manifestFiles: ConfigurableFileCollection

    @get:LocalState
    abstract val localIndexDb: RegularFileProperty

    @get:OutputFile
    abstract val indexReport: RegularFileProperty

    @TaskAction
    fun update() {
        val dbFile = localIndexDb.get().asFile
        dbFile.parentFile.mkdirs()
        val hadWarmLocalState = dbFile.exists() && dbFile.length() > 0

        val entries = manifestFiles.files
            .filter { it.isFile }
            .sortedBy { it.name }
            .flatMap { it.readLines() }
            .filter { it.isNotBlank() }

        val digest = MessageDigest.getInstance("SHA-256")
            .digest(entries.joinToString("\n").toByteArray())
            .joinToString("") { "%02x".format(it) }

        dbFile.writeText("index_v1:$digest:${entries.size}\n")
        val out = indexReport.get().asFile
        out.parentFile.mkdirs()
        // Deterministic output regardless of whether local state was warm (warmness logged separately)
        out.writeText("entries=${entries.size}\ndigest=$digest\n")
        logger.lifecycle("ABR02_LOCAL_STATE_TASK warmLocalState=$hadWarmLocalState digest=$digest")
    }
}

val generateFeatureManifest = tasks.register<GenerateFeatureManifestTask>("generateFeatureManifest") {
    sourceFiles.from(fileTree("src/main/kotlin"))
    manifestFile.set(layout.buildDirectory.file("generated/abr02/feature-manifest.txt"))
}

val updateLocalFeatureIndex = tasks.register<UpdateLocalFeatureIndexTask>("updateLocalFeatureIndex") {
    manifestFiles.from(generateFeatureManifest.flatMap { it.manifestFile })
    localIndexDb.set(layout.buildDirectory.file("local-state/feature-index.db"))
    indexReport.set(layout.buildDirectory.file("generated/abr02/feature-index-report.txt"))
}

tasks.named("assemble") {
    dependsOn(generateFeatureManifest, updateLocalFeatureIndex)
}

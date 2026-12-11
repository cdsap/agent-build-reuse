package io.github.cdsap.agentbuildreuse.testevidence

enum class SelectionKind {
    NONE,
    FULL_CLASS,
    METHOD,
    WILDCARD,
    AMBIGUOUS
}

data class SelectionAnalysis(
    val kind: SelectionKind,
    val selectedClasses: Set<String> = emptySet()
)

/**
 * Hardened test selection analyzer fixing the class-name truncation and filter discrepancy issues
 * identified in agent-test-reuse v0.1.0.
 */
class HardenedTestSelectionAnalyzer {

    fun analyze(
        commandLineIncludes: List<String>,
        filterIncludes: Set<String>,
        filterExcludes: Set<String>
    ): SelectionAnalysis {
        if (filterExcludes.isNotEmpty()) {
            return SelectionAnalysis(SelectionKind.AMBIGUOUS)
        }
        val includes = (commandLineIncludes + filterIncludes)
            .map { it.trim() }
            .filter { it.isNotEmpty() }
            .distinct()

        if (includes.isEmpty()) {
            return SelectionAnalysis(SelectionKind.NONE)
        }

        val classified = includes.map { it to classify(it) }
        val kinds = classified.map { it.second }.toSet()
        if (kinds.size > 1 || SelectionKind.WILDCARD in kinds || SelectionKind.AMBIGUOUS in kinds) {
            return SelectionAnalysis(SelectionKind.WILDCARD)
        }

        return when (kinds.single()) {
            SelectionKind.FULL_CLASS -> SelectionAnalysis(
                kind = SelectionKind.FULL_CLASS,
                selectedClasses = classified.map { it.first }.toSet()
            )
            SelectionKind.METHOD -> SelectionAnalysis(SelectionKind.METHOD)
            SelectionKind.NONE -> SelectionAnalysis(SelectionKind.NONE)
            else -> SelectionAnalysis(SelectionKind.AMBIGUOUS)
        }
    }

    private fun classify(pattern: String): SelectionKind {
        if (pattern.contains('*') || pattern.contains('?')) {
            return SelectionKind.WILDCARD
        }
        if (pattern.contains('#') || pattern.contains('(') || pattern.contains(')')) {
            return SelectionKind.METHOD
        }
        val segments = pattern.split('.')
        if (segments.any { it.isEmpty() }) {
            return SelectionKind.AMBIGUOUS
        }
        val last = segments.last()
        // If the final segment starts with lowercase and the previous segment starts with uppercase,
        // e.g. com.example.FooTest.testSomething -> METHOD; com.example.FooTest -> FULL_CLASS.
        return if (last[0].isLowerCase()) {
            SelectionKind.METHOD
        } else {
            SelectionKind.FULL_CLASS
        }
    }
}

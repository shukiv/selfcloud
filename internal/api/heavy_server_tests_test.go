// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"sync"
	"testing"
)

// heavyServerTest is one test that calls parallelUnlessRace and so builds a server.
type heavyServerTest struct {
	name string
	fn   func(*testing.T)
}

// heavyServerTestRunnerName is the top-level test that runs the heavy tests under race.
const heavyServerTestRunnerName = "TestServerTestsUnderRace"

// heavyServerTests lists every test that calls parallelUnlessRace. The guard test fails when a caller is missing here
// or when this table names a test that does not call it. Platform-only callers append to it from their own file.
var heavyServerTests = []heavyServerTest{
	{name: "TestAStoppedNoticeWhoseCancellerWasDeletedShowsActorGone", fn: TestAStoppedNoticeWhoseCancellerWasDeletedShowsActorGone},
	{name: "TestAbandonedImportIsQueuedAgain", fn: TestAbandonedImportIsQueuedAgain},
	{name: "TestAccountDeleteDoesNotOverlapImports", fn: TestAccountDeleteDoesNotOverlapImports},
	{name: "TestAccountDeleteInBatchesAndAfterACrash", fn: TestAccountDeleteInBatchesAndAfterACrash},
	{name: "TestAccountDeleteIsRecordedInstallationWide", fn: TestAccountDeleteIsRecordedInstallationWide},
	{name: "TestAccountKeyOfAnotherAccountFindsNothing", fn: TestAccountKeyOfAnotherAccountFindsNothing},
	{name: "TestAccountKeySearchesItsAccount", fn: TestAccountKeySearchesItsAccount},
	{name: "TestAccountShareCountsZipReservations", fn: TestAccountShareCountsZipReservations},
	{name: "TestAccountShowsTheArchiveSwitch", fn: TestAccountShowsTheArchiveSwitch},
	{name: "TestActivityActionsAreReviewed", fn: TestActivityActionsAreReviewed},
	{name: "TestActivityActorKinds", fn: TestActivityActorKinds},
	{name: "TestActivityProjectionKeepsOnlyListedKeys", fn: TestActivityProjectionKeepsOnlyListedKeys},
	{name: "TestAlbumCoverAccountQueueCap", fn: TestAlbumCoverAccountQueueCap},
	{name: "TestAlbumCoverEnqueueIsLimited", fn: TestAlbumCoverEnqueueIsLimited},
	{name: "TestAlbumCoverHeadNeverStartsOrReopensWork", fn: TestAlbumCoverHeadNeverStartsOrReopensWork},
	{name: "TestAlbumCoverOffAndNotAudio", fn: TestAlbumCoverOffAndNotAudio},
	{name: "TestAlbumCoverRoute", fn: TestAlbumCoverRoute},
	{name: "TestAlbumCoverStateIsPrivatePerAccount", fn: TestAlbumCoverStateIsPrivatePerAccount},
	{name: "TestAnOlderImportNoticeIsMailedBeforeNewerComments", fn: TestAnOlderImportNoticeIsMailedBeforeNewerComments},
	{name: "TestAnotherMemberGetsNothing", fn: TestAnotherMemberGetsNothing},
	{name: "TestAnotherPersonsNoticeIsNotMailed", fn: TestAnotherPersonsNoticeIsNotMailed},
	{name: "TestAnotherUsersImportRequestDoesNotHoldTheArchive", fn: TestAnotherUsersImportRequestDoesNotHoldTheArchive},
	{name: "TestArchiveDigestErrorIsRefused", fn: TestArchiveDigestErrorIsRefused},
	{name: "TestCLIInstallScriptEndToEnd", fn: TestCLIInstallScriptEndToEnd},
	{name: "TestCancelBySomeoneElseMakesAStoppedNotice", fn: TestCancelBySomeoneElseMakesAStoppedNotice},
	{name: "TestCancelByTheStarterMakesNoNotice", fn: TestCancelByTheStarterMakesNoNotice},
	{name: "TestCancelledStageTurnLeavesTheImportInStage", fn: TestCancelledStageTurnLeavesTheImportInStage},
	{name: "TestDeletingTheTargetEndsItsImport", fn: TestDeletingTheTargetEndsItsImport},
	{name: "TestDisabledStarterGetsNoNotice", fn: TestDisabledStarterGetsNoNotice},
	{name: "TestDropVisitorCannotUploadAnArchive", fn: TestDropVisitorCannotUploadAnArchive},
	{name: "TestEndWrittenTwiceMakesOneNotice", fn: TestEndWrittenTwiceMakesOneNotice},
	{name: "TestExpiredPausedImportNotifiesStoppedWithItsReason", fn: TestExpiredPausedImportNotifiesStoppedWithItsReason},
	{name: "TestFF1RoutesDeclareTheirFilters", fn: TestFF1RoutesDeclareTheirFilters},
	{name: "TestFailedZipJobNamesItsCode", fn: TestFailedZipJobNamesItsCode},
	{name: "TestFailedZipJobNamesItsStorageReason", fn: TestFailedZipJobNamesItsStorageReason},
	{name: "TestGzipTarStagesAtLeastOneEntryPerTurn", fn: TestGzipTarStagesAtLeastOneEntryPerTurn},
	{name: "TestImportArchiveCannotBeCommittedAsAFile", fn: TestImportArchiveCannotBeCommittedAsAFile},
	{name: "TestImportArchiveExpiryRunsFromTheLastWrite", fn: TestImportArchiveExpiryRunsFromTheLastWrite},
	{name: "TestImportArchiveIsReservedAgainstQuota", fn: TestImportArchiveIsReservedAgainstQuota},
	{name: "TestImportArchiveReleasesNoOtherReservation", fn: TestImportArchiveReleasesNoOtherReservation},
	{name: "TestImportArchiveReservationEndsOnce", fn: TestImportArchiveReservationEndsOnce},
	{name: "TestImportArchiveUploadExpiresAfterADay", fn: TestImportArchiveUploadExpiresAfterADay},
	{name: "TestImportArchiveUploadsAreCapped", fn: TestImportArchiveUploadsAreCapped},
	{name: "TestImportCapsUnfinishedImportsPerUser", fn: TestImportCapsUnfinishedImportsPerUser},
	{name: "TestImportDedupeDoesNotCrossUsers", fn: TestImportDedupeDoesNotCrossUsers},
	{name: "TestImportDedupeIsScopedToUserAndPlace", fn: TestImportDedupeIsScopedToUserAndPlace},
	{name: "TestImportDoneNotifiesTheStarterAndMailsIt", fn: TestImportDoneNotifiesTheStarterAndMailsIt},
	{name: "TestImportEntryCheckSeesReservationMadeAfterIt", fn: TestImportEntryCheckSeesReservationMadeAfterIt},
	{name: "TestImportEntryCountsPieceBytesInFlight", fn: TestImportEntryCountsPieceBytesInFlight},
	{name: "TestImportEntryLargerThanSharePauses", fn: TestImportEntryLargerThanSharePauses},
	{name: "TestImportEntryLargerThanTheDiskPauses", fn: TestImportEntryLargerThanTheDiskPauses},
	{name: "TestImportEventCarriesIDsAndCountsOnly", fn: TestImportEventCarriesIDsAndCountsOnly},
	{name: "TestImportFailedNotifiesWithItsReason", fn: TestImportFailedNotifiesWithItsReason},
	{name: "TestImportFailureLeaksNoServerText", fn: TestImportFailureLeaksNoServerText},
	{name: "TestImportKeepsUploadWhenDatabaseStepFailsAndCanRetry", fn: TestImportKeepsUploadWhenDatabaseStepFailsAndCanRetry},
	{name: "TestImportMailIsInTheStartersLanguage", fn: TestImportMailIsInTheStartersLanguage},
	{name: "TestImportMailsShareTheHourlyBudget", fn: TestImportMailsShareTheHourlyBudget},
	{name: "TestImportNameClashFollowsOnConflict", fn: TestImportNameClashFollowsOnConflict},
	{name: "TestImportNoticeAtTheSpaceRootNamesTheSpace", fn: TestImportNoticeAtTheSpaceRootNamesTheSpace},
	{name: "TestImportNoticeNamesTheTargetFromItsCurrentPlace", fn: TestImportNoticeNamesTheTargetFromItsCurrentPlace},
	{name: "TestImportNoticeNamesTheTargetNotTheSpace", fn: TestImportNoticeNamesTheTargetNotTheSpace},
	{name: "TestImportNoticeWithCommentsOffStillShows", fn: TestImportNoticeWithCommentsOffStillShows},
	{name: "TestImportNoticeWithoutMailerQueuesNoMail", fn: TestImportNoticeWithoutMailerQueuesNoMail},
	{name: "TestImportPanicReleasesTheFlightLock", fn: TestImportPanicReleasesTheFlightLock},
	{name: "TestImportParentFileRefusalKeepsFolderParity", fn: TestImportParentFileRefusalKeepsFolderParity},
	{name: "TestImportPauseResumeAndCancel", fn: TestImportPauseResumeAndCancel},
	{name: "TestImportPublishRechecksReusedDirectories", fn: TestImportPublishRechecksReusedDirectories},
	{name: "TestImportPublishRefusesAReusedDirectoryMovedOutOfTheTarget", fn: TestImportPublishRefusesAReusedDirectoryMovedOutOfTheTarget},
	{name: "TestImportQuotaAndRightsAreCheckedAtCreation", fn: TestImportQuotaAndRightsAreCheckedAtCreation},
	{name: "TestImportReservationIsHeldOnce", fn: TestImportReservationIsHeldOnce},
	{name: "TestImportRestartReportsOnlyTheCode", fn: TestImportRestartReportsOnlyTheCode},
	{name: "TestImportRestartResumesAndCopiesNothingTwice", fn: TestImportRestartResumesAndCopiesNothingTwice},
	{name: "TestImportResumeReleasesItsStaleReservation", fn: TestImportResumeReleasesItsStaleReservation},
	{name: "TestImportResumeReportsOnlyTheCode", fn: TestImportResumeReportsOnlyTheCode},
	{name: "TestImportRetryReusesArchiveAfterCommitFailure", fn: TestImportRetryReusesArchiveAfterCommitFailure},
	{name: "TestImportRightsAndTheAccountSwitch", fn: TestImportRightsAndTheAccountSwitch},
	{name: "TestImportRightsAreCheckedAtPublish", fn: TestImportRightsAreCheckedAtPublish},
	{name: "TestImportRightsAreCheckedAtResume", fn: TestImportRightsAreCheckedAtResume},
	{name: "TestImportScanCountsTheOtherUnfinishedImports", fn: TestImportScanCountsTheOtherUnfinishedImports},
	{name: "TestImportShareExcludesOwnArchiveAndStagedFiles", fn: TestImportShareExcludesOwnArchiveAndStagedFiles},
	{name: "TestImportTarLinkFailsCleanly", fn: TestImportTarLinkFailsCleanly},
	{name: "TestImportTargetMovedBeforePublishFails", fn: TestImportTargetMovedBeforePublishFails},
	{name: "TestImportTwoArchivesWithTheSamePathsAreBothImported", fn: TestImportTwoArchivesWithTheSamePathsAreBothImported},
	{name: "TestImportWindowIsTheBaseOrTwiceTheReach", fn: TestImportWindowIsTheBaseOrTwiceTheReach},
	{name: "TestImportWithoutArchiveNameIsMailedWithAFallback", fn: TestImportWithoutArchiveNameIsMailedWithAFallback},
	{name: "TestImportZipCopiesTheTreeAndAudits", fn: TestImportZipCopiesTheTreeAndAudits},
	{name: "TestImportZipSlipIsRefusedAtCreation", fn: TestImportZipSlipIsRefusedAtCreation},
	{name: "TestInsertVisitorZipBumpsCreationPastTheCredentials", fn: TestInsertVisitorZipBumpsCreationPastTheCredentials},
	{name: "TestJobReadableCurrentRuleUnchanged", fn: TestJobReadableCurrentRuleUnchanged},
	{name: "TestLargeCopyAppearsAfterTheIndexJob", fn: TestLargeCopyAppearsAfterTheIndexJob},
	{name: "TestListImportsPagesByKeyset", fn: TestListImportsPagesByKeyset},
	{name: "TestListImportsRefusesAnAdminAndAnAccountKey", fn: TestListImportsRefusesAnAdminAndAnAccountKey},
	{name: "TestListImportsShowsOnlyTheCallersOwnNewestFirst", fn: TestListImportsShowsOnlyTheCallersOwnNewestFirst},
	{name: "TestMixedCommentAndImportRowsMakeOneDigest", fn: TestMixedCommentAndImportRowsMakeOneDigest},
	{name: "TestMusicLibraryAnswersBeforeQueueingReads", fn: TestMusicLibraryAnswersBeforeQueueingReads},
	{name: "TestMusicLibraryBulkLimit", fn: TestMusicLibraryBulkLimit},
	{name: "TestMusicLibraryCacheIsPerScope", fn: TestMusicLibraryCacheIsPerScope},
	{name: "TestMusicLibraryGrouping", fn: TestMusicLibraryGrouping},
	{name: "TestMusicLibraryLiveSwitchAndFullUploadQueue", fn: TestMusicLibraryLiveSwitchAndFullUploadQueue},
	{name: "TestMusicLibraryOpenLeavesOutASongTrashedAfterTheList", fn: TestMusicLibraryOpenLeavesOutASongTrashedAfterTheList},
	{name: "TestMusicLibraryOpenUsesScanForAMinute", fn: TestMusicLibraryOpenUsesScanForAMinute},
	{name: "TestMusicLibraryRefusesVisitor", fn: TestMusicLibraryRefusesVisitor},
	{name: "TestMusicLibraryTracksLeaveOutASongTrashedAfterTheScan", fn: TestMusicLibraryTracksLeaveOutASongTrashedAfterTheScan},
	{name: "TestMusicLibraryVisibilityAndLimit", fn: TestMusicLibraryVisibilityAndLimit},
	{name: "TestNewerTagsAndLyricsAreServed", fn: TestNewerTagsAndLyricsAreServed},
	{name: "TestNodeKindComparisonsAreReviewed", fn: TestNodeKindComparisonsAreReviewed},
	{name: "TestNodeLinkSignerPayloadsBindEveryMakerKind", fn: TestNodeLinkSignerPayloadsBindEveryMakerKind},
	{name: "TestParityRefusesCarriageReturn", fn: TestParityRefusesCarriageReturn},
	{name: "TestPausedImportExpires", fn: TestPausedImportExpires},
	{name: "TestPausedImportWithATrashedTargetExpires", fn: TestPausedImportWithATrashedTargetExpires},
	{name: "TestPausedStagedImportStillHoldsItsQuota", fn: TestPausedStagedImportStillHoldsItsQuota},
	{name: "TestPoisonImportEndsItsCleanup", fn: TestPoisonImportEndsItsCleanup},
	{name: "TestPoisonImportEndsWithAFailureEventAndAudit", fn: TestPoisonImportEndsWithAFailureEventAndAudit},
	{name: "TestPoisonImportIsNotRequeuedForever", fn: TestPoisonImportIsNotRequeuedForever},
	{name: "TestPreviousReadersTagsAreServedUntilTheNewRead", fn: TestPreviousReadersTagsAreServedUntilTheNewRead},
	{name: "TestPreviousReadersTagsAreServedWhenTheBudgetIsSpent", fn: TestPreviousReadersTagsAreServedWhenTheBudgetIsSpent},
	{name: "TestPurgedReusedDirectoryFailsWithTargetMoved", fn: TestPurgedReusedDirectoryFailsWithTargetMoved},
	{name: "TestPurgingTheTargetDirectoryEndsItsImport", fn: TestPurgingTheTargetDirectoryEndsItsImport},
	{name: "TestRecountKeepsTheArchiveReservation", fn: TestRecountKeepsTheArchiveReservation},
	{name: "TestReimportClashesWithALiveFileByPolicy", fn: TestReimportClashesWithALiveFileByPolicy},
	{name: "TestReimportUnderAReusedDirectoryKeepsItsNames", fn: TestReimportUnderAReusedDirectoryKeepsItsNames},
	{name: "TestRemovingTheTargetKeepsTheUsageOfLiveFiles", fn: TestRemovingTheTargetKeepsTheUsageOfLiveFiles},
	{name: "TestResumeIntoATrashedTargetKeepsItPaused", fn: TestResumeIntoATrashedTargetKeepsItPaused},
	{name: "TestResumeRefusedForDowngradedRightsEndsTheImport", fn: TestResumeRefusedForDowngradedRightsEndsTheImport},
	{name: "TestResumeRefusedForDowngradedRightsIntoATrashedTargetEndsOnce", fn: TestResumeRefusedForDowngradedRightsIntoATrashedTargetEndsOnce},
	{name: "TestResumeRefusedForLostRightsEndsTheImport", fn: TestResumeRefusedForLostRightsEndsTheImport},
	{name: "TestResumeRefusedForLostRightsIntoATrashedTargetEndsOnce", fn: TestResumeRefusedForLostRightsIntoATrashedTargetEndsOnce},
	{name: "TestRetentionKeepsAnImportWhoseCleanupDidNotEnd", fn: TestRetentionKeepsAnImportWhoseCleanupDidNotEnd},
	{name: "TestSearchCursorAfterAKeyRotationStartsAgain", fn: TestSearchCursorAfterAKeyRotationStartsAgain},
	{name: "TestSearchCursorIsBoundToItsCallerAndAccount", fn: TestSearchCursorIsBoundToItsCallerAndAccount},
	{name: "TestSearchCursorRefusesAChangedLabelFilter", fn: TestSearchCursorRefusesAChangedLabelFilter},
	{name: "TestSearchDeadlineAnswersUnavailable", fn: TestSearchDeadlineAnswersUnavailable},
	{name: "TestSearchDoesNotReadAnotherAccount", fn: TestSearchDoesNotReadAnotherAccount},
	{name: "TestSearchFindsTheSampleWithTheChosenTokenizers", fn: TestSearchFindsTheSampleWithTheChosenTokenizers},
	{name: "TestSearchFollowsTheTokenNodeScope", fn: TestSearchFollowsTheTokenNodeScope},
	{name: "TestSearchFollowsTheTokenScope", fn: TestSearchFollowsTheTokenScope},
	{name: "TestSearchHidesTrashedNodesUntilRestored", fn: TestSearchHidesTrashedNodesUntilRestored},
	{name: "TestSearchIsOffWhenConfiguredOff", fn: TestSearchIsOffWhenConfiguredOff},
	{name: "TestSearchLabelFilters", fn: TestSearchLabelFilters},
	{name: "TestSearchLabelPagesAcrossThreePages", fn: TestSearchLabelPagesAcrossThreePages},
	{name: "TestSearchPagesWithoutTotals", fn: TestSearchPagesWithoutTotals},
	{name: "TestSearchPassesUnreadableMatches", fn: TestSearchPassesUnreadableMatches},
	{name: "TestSearchRateLimit", fn: TestSearchRateLimit},
	{name: "TestSearchRestrictedLabelMatchesOnlyAManager", fn: TestSearchRestrictedLabelMatchesOnlyAManager},
	{name: "TestSearchShowsNothingTheCallerCannotRead", fn: TestSearchShowsNothingTheCallerCannotRead},
	{name: "TestSearchValidatesItsParameters", fn: TestSearchValidatesItsParameters},
	{name: "TestSecondImportRequestForAnArchiveIsLockedNotFailed", fn: TestSecondImportRequestForAnArchiveIsLockedNotFailed},
	{name: "TestSmallCopyIsSearchableAtOnce", fn: TestSmallCopyIsSearchableAtOnce},
	{name: "TestStagedEntriesAreNotListedUnderAReusedDirectory", fn: TestStagedEntriesAreNotListedUnderAReusedDirectory},
	{name: "TestStaleTagsOfARemovedBlobAreStillServed", fn: TestStaleTagsOfARemovedBlobAreStillServed},
	{name: "TestStarterDisabledAfterTheEndGetsNoMail", fn: TestStarterDisabledAfterTheEndGetsNoMail},
	{name: "TestStarterWhoLostReachGetsNoMail", fn: TestStarterWhoLostReachGetsNoMail},
	{name: "TestTagsBatchAnswersInPartWhenTheBudgetRunsOut", fn: TestTagsBatchAnswersInPartWhenTheBudgetRunsOut},
	{name: "TestTargetRemovedMidRunEndsTheJobQuietly", fn: TestTargetRemovedMidRunEndsTheJobQuietly},
	{name: "TestTokenMintedByAccountKeyIsConfined", fn: TestTokenMintedByAccountKeyIsConfined},
	{name: "TestTooManyImportsNamesTheBlockingImport", fn: TestTooManyImportsNamesTheBlockingImport},
	{name: "TestTooManyImportsOnResumeNamesTheBlockingImport", fn: TestTooManyImportsOnResumeNamesTheBlockingImport},
	{name: "TestTurnAfterASlowReachStagesAtLeastOneEntry", fn: TestTurnAfterASlowReachStagesAtLeastOneEntry},
	{name: "TestTurnAfterASlowReachStagesMoreThanOneEntry", fn: TestTurnAfterASlowReachStagesMoreThanOneEntry},
	{name: "TestUploadRefusedWhileZipReservesDisk", fn: TestUploadRefusedWhileZipReservesDisk},
	{name: "TestUploadShareCountsImportArchiveAndStagedFiles", fn: TestUploadShareCountsImportArchiveAndStagedFiles},
	{name: "TestVideoLibraryGrouping", fn: TestVideoLibraryGrouping},
	{name: "TestVideoLibrarySelfMarkedCopiesInMovieFolder", fn: TestVideoLibrarySelfMarkedCopiesInMovieFolder},
	{name: "TestVideoLibraryFolderOfPartsIsNoMovie", fn: TestVideoLibraryFolderOfPartsIsNoMovie},
	{name: "TestVideoLibrarySelfMarkedMovieBesideABonus", fn: TestVideoLibrarySelfMarkedMovieBesideABonus},
	{name: "TestVideoLibraryHidesUnreachedFolderNames", fn: TestVideoLibraryHidesUnreachedFolderNames},
	{name: "TestVideoLibraryLimit", fn: TestVideoLibraryLimit},
	{name: "TestVideoLibraryPosterFolderWithoutImage", fn: TestVideoLibraryPosterFolderWithoutImage},
	{name: "TestVideoLibraryPosterLooseMovie", fn: TestVideoLibraryPosterLooseMovie},
	{name: "TestVideoLibraryPosterOrder", fn: TestVideoLibraryPosterOrder},
	{name: "TestVideoLibraryPosterSingleVideoGrant", fn: TestVideoLibraryPosterSingleVideoGrant},
	{name: "TestVideoLibraryQueryValidation", fn: TestVideoLibraryQueryValidation},
	{name: "TestVideoLibraryRefusesVisitor", fn: TestVideoLibraryRefusesVisitor},
	{name: "TestVideoLibraryShowLeavesOutEpisodeTrashedAfterTheScan", fn: TestVideoLibraryShowLeavesOutEpisodeTrashedAfterTheScan},
	{name: "TestVideoLibraryShowOpenUsesScanForAMinute", fn: TestVideoLibraryShowOpenUsesScanForAMinute},
	{name: "TestVideoLibraryVisibility", fn: TestVideoLibraryVisibility},
	{name: "TestVideoSandboxProbeFallbackContract", fn: TestVideoSandboxProbeFallbackContract},
	{name: "TestVideoThumbnailOffAndMissingFFmpegDoNotQueue", fn: TestVideoThumbnailOffAndMissingFFmpegDoNotQueue},
	{name: "TestVideoThumbnailUnavailableReasons", fn: TestVideoThumbnailUnavailableReasons},
	{name: "TestWebhookCopyReportsEachCreatedFile", fn: TestWebhookCopyReportsEachCreatedFile},
	{name: "TestWebhookDeletedUsersFilesAtAndAboveThreshold", fn: TestWebhookDeletedUsersFilesAtAndAboveThreshold},
	{name: "TestWebhookDeletedUsersFilesReportMoves", fn: TestWebhookDeletedUsersFilesReportMoves},
	{name: "TestWebhookEventFailureRollsBackTheChange", fn: TestWebhookEventFailureRollsBackTheChange},
	{name: "TestWebhookEventsFollowFileRoutes", fn: TestWebhookEventsFollowFileRoutes},
	{name: "TestWebhookEventsStayInTheirAccount", fn: TestWebhookEventsStayInTheirAccount},
	{name: "TestWebhookOwnershipTransferAtAndAboveThreshold", fn: TestWebhookOwnershipTransferAtAndAboveThreshold},
	{name: "TestWebhookOwnershipTransferReportsOnlyAMove", fn: TestWebhookOwnershipTransferReportsOnlyAMove},
	{name: "TestWebhookPausedEndpointGetsNothing", fn: TestWebhookPausedEndpointGetsNothing},
	{name: "TestWebhookPayloadsHoldNoContentOrSecret", fn: TestWebhookPayloadsHoldNoContentOrSecret},
	{name: "TestWebhookPersonalFileReachesAccountKeyEndpoint", fn: TestWebhookPersonalFileReachesAccountKeyEndpoint},
	{name: "TestWebhookReplaceOnCopyReportsDisplacedFile", fn: TestWebhookReplaceOnCopyReportsDisplacedFile},
	{name: "TestWebhookReplaceOnMoveReportsDisplacedFile", fn: TestWebhookReplaceOnMoveReportsDisplacedFile},
	{name: "TestWebhookShortcutEventHoldsNoTarget", fn: TestWebhookShortcutEventHoldsNoTarget},
	{name: "TestWebhookUploadReplaceReportsUpdateThenCompletion", fn: TestWebhookUploadReplaceReportsUpdateThenCompletion},
	{name: "TestWebhookUploadReportsCompletion", fn: TestWebhookUploadReportsCompletion},
	{name: "TestWebhookUserEvents", fn: TestWebhookUserEvents},
	{name: "TestWebhookVersionRestoreReportsUpdate", fn: TestWebhookVersionRestoreReportsUpdate},
	{name: "TestZip64EntriesAndCountPastTheLimits", fn: TestZip64EntriesAndCountPastTheLimits},
	{name: "TestZipAccountDeletionRemovesItsFiles", fn: TestZipAccountDeletionRemovesItsFiles},
	{name: "TestZipAccountDiskShare", fn: TestZipAccountDiskShare},
	{name: "TestZipCallerMatrix", fn: TestZipCallerMatrix},
	{name: "TestZipComponentsAreSafe", fn: TestZipComponentsAreSafe},
	{name: "TestZipCountsUnfinishedPerCaller", fn: TestZipCountsUnfinishedPerCaller},
	{name: "TestZipCrashStartsOverAndLeavesNothing", fn: TestZipCrashStartsOverAndLeavesNothing},
	{name: "TestZipDeleteRemovesTheFile", fn: TestZipDeleteRemovesTheFile},
	{name: "TestZipDeleteSucceedsWhenFileRemovalFails", fn: TestZipDeleteSucceedsWhenFileRemovalFails},
	{name: "TestZipDetectsAContentsMismatch", fn: TestZipDetectsAContentsMismatch},
	{name: "TestZipDiskBudgetCountsReadyAndReserved", fn: TestZipDiskBudgetCountsReadyAndReserved},
	{name: "TestZipDispositionNotAskable", fn: TestZipDispositionNotAskable},
	{name: "TestZipDownloadResumesWithRange", fn: TestZipDownloadResumesWithRange},
	{name: "TestZipFailedRowsAreSwept", fn: TestZipFailedRowsAreSwept},
	{name: "TestZipFailsWhenAFilesBlobIsPurgedBeforeItsEntry", fn: TestZipFailsWhenAFilesBlobIsPurgedBeforeItsEntry},
	{name: "TestZipFaultFailsTheJobAndRemovesItsFiles", fn: TestZipFaultFailsTheJobAndRemovesItsFiles},
	{name: "TestZipFollowsTrashAndDeleteRefusesWhilePending", fn: TestZipFollowsTrashAndDeleteRefusesWhilePending},
	{name: "TestZipGetAllowsUncovered", fn: TestZipGetAllowsUncovered},
	{name: "TestZipGetKeepsAnswerForContributor", fn: TestZipGetKeepsAnswerForContributor},
	{name: "TestZipGetRefusesAfterDemotion", fn: TestZipGetRefusesAfterDemotion},
	{name: "TestZipGetRefusesCoveredFileInUncoveredFolder", fn: TestZipGetRefusesCoveredFileInUncoveredFolder},
	{name: "TestZipIsForItsMakerAndCheckedEveryCall", fn: TestZipIsForItsMakerAndCheckedEveryCall},
	{name: "TestZipJobRefusesARevokeBeforePublish", fn: TestZipJobRefusesARevokeBeforePublish},
	{name: "TestZipJobRefusesARevokeBetweenTurns", fn: TestZipJobRefusesARevokeBetweenTurns},
	{name: "TestZipJobRefusesARevokedToken", fn: TestZipJobRefusesARevokedToken},
	{name: "TestZipLeftOutSubtreeCountsEveryNode", fn: TestZipLeftOutSubtreeCountsEveryNode},
	{name: "TestZipLimitCountsNodesSkippedForAccess", fn: TestZipLimitCountsNodesSkippedForAccess},
	{name: "TestZipLimitIsARunningTotalAcrossRoots", fn: TestZipLimitIsARunningTotalAcrossRoots},
	{name: "TestZipLimitsRefuseBeforeWriting", fn: TestZipLimitsRefuseBeforeWriting},
	{name: "TestZipLinkRouteStates", fn: TestZipLinkRouteStates},
	{name: "TestZipLongExtensionCollisionDoesNotPanic", fn: TestZipLongExtensionCollisionDoesNotPanic},
	{name: "TestZipMakerRefusesAZipOlderThanTheCredentials", fn: TestZipMakerRefusesAZipOlderThanTheCredentials},
	{name: "TestZipOrphanFilesAreSwept", fn: TestZipOrphanFilesAreSwept},
	{name: "TestZipPanicReleasesTheWork", fn: TestZipPanicReleasesTheWork},
	{name: "TestZipPlanAccessReadsGrowWithPages", fn: TestZipPlanAccessReadsGrowWithPages},
	{name: "TestZipPlanBatchedMatchesPerNode", fn: TestZipPlanBatchedMatchesPerNode},
	{name: "TestZipPlanDropsNoDownloadCacheBetweenTurns", fn: TestZipPlanDropsNoDownloadCacheBetweenTurns},
	{name: "TestZipPlanNoDownloadFailsLikeBefore", fn: TestZipPlanNoDownloadFailsLikeBefore},
	{name: "TestZipPlanYieldsDuringTheWalk", fn: TestZipPlanYieldsDuringTheWalk},
	{name: "TestZipRefusedWhileUploadReservesDisk", fn: TestZipRefusedWhileUploadReservesDisk},
	{name: "TestZipRefusesRestrictedRootsAndCountsShortcuts", fn: TestZipRefusesRestrictedRootsAndCountsShortcuts},
	{name: "TestZipRequestRefusals", fn: TestZipRequestRefusals},
	{name: "TestZipRestartNotRefusedByItsOwnReservation", fn: TestZipRestartNotRefusedByItsOwnReservation},
	{name: "TestZipRestrictedAfterRequestFailsTheJob", fn: TestZipRestrictedAfterRequestFailsTheJob},
	{name: "TestZipRestrictedMatchesDownloadRestricted", fn: TestZipRestrictedMatchesDownloadRestricted},
	{name: "TestZipRootsWithTheSameNameStayDistinct", fn: TestZipRootsWithTheSameNameStayDistinct},
	{name: "TestZipRoundTripKeepsTheTreeAndNames", fn: TestZipRoundTripKeepsTheTreeAndNames},
	{name: "TestZipRowDeletedReleasesItsPlan", fn: TestZipRowDeletedReleasesItsPlan},
	{name: "TestZipSiblingNamesStayDistinct", fn: TestZipSiblingNamesStayDistinct},
	{name: "TestZipSignedLinkDiesWithTheLink", fn: TestZipSignedLinkDiesWithTheLink},
	{name: "TestZipSignedLinkRefusals", fn: TestZipSignedLinkRefusals},
	{name: "TestZipStartCountsPieceBytesInFlight", fn: TestZipStartCountsPieceBytesInFlight},
	{name: "TestZipSweepRemovesExpiredAndAbandoned", fn: TestZipSweepRemovesExpiredAndAbandoned},
	{name: "TestZipTreeReadsAtMostTheLimit", fn: TestZipTreeReadsAtMostTheLimit},
	{name: "TestZipVisitorAddressRateLimit", fn: TestZipVisitorAddressRateLimit},
	{name: "TestZipVisitorByteCap", fn: TestZipVisitorByteCap},
	{name: "TestZipVisitorCreateRefusedWhenARotationLandsBeforeTheWrite", fn: TestZipVisitorCreateRefusedWhenARotationLandsBeforeTheWrite},
	{name: "TestZipVisitorDeleteLinkRemovesZip", fn: TestZipVisitorDeleteLinkRemovesZip},
	{name: "TestZipVisitorHalfDisk", fn: TestZipVisitorHalfDisk},
	{name: "TestZipVisitorLinkDiesMidJob", fn: TestZipVisitorLinkDiesMidJob},
	{name: "TestZipVisitorMakesAndDownloads", fn: TestZipVisitorMakesAndDownloads},
	{name: "TestZipVisitorMustChangePaused", fn: TestZipVisitorMustChangePaused},
	{name: "TestZipVisitorPerLinkAndAccountCaps", fn: TestZipVisitorPerLinkAndAccountCaps},
	{name: "TestZipVisitorRestrictedRoot", fn: TestZipVisitorRestrictedRoot},
	{name: "TestZipVisitorReusesOneZipPerLink", fn: TestZipVisitorReusesOneZipPerLink},
	{name: "TestZipVisitorRootsAreTheLinks", fn: TestZipVisitorRootsAreTheLinks},
	{name: "TestZipVisitorRotationEndsTheZips", fn: TestZipVisitorRotationEndsTheZips},
	{name: "TestZipWalkErrorFailsTheZip", fn: TestZipWalkErrorFailsTheZip},
	{name: "TestZipYieldsItsTurnAndResumes", fn: TestZipYieldsItsTurnAndResumes},
}

// TestHeavySkip pins the rule that a filtered race run never ends green with a heavy test silently skipped: only
// empty -run and -skip patterns let the runner take a top-level caller.
func TestHeavySkip(t *testing.T) {
	cases := []struct {
		runPattern  string
		skipPattern string
		testName    string
		skip        bool
	}{
		{"", "", "TestX", true},
		{"TestX", "", "TestX", false},
		{"", "", "TestServerTestsUnderRace/TestX", false},
		{"TestServerTestsUnderRace", "", "TestServerTestsUnderRace/TestX", false},
		{"", "TestServerTestsUnderRace", "TestX", false},
		{"", "TestY", "TestX", false},
	}
	for _, c := range cases {
		if got := heavySkip(c.runPattern, c.skipPattern, c.testName); got != c.skip {
			t.Errorf("heavySkip(%q, %q, %q) = %v, want %v", c.runPattern, c.skipPattern, c.testName, got, c.skip)
		}
	}
}

// TestServerTestsUnderRace runs the heavy server-building tests from its own pool of two goroutines while the light
// parallel tests use the other -parallel slots.
//
// Under race those tests skip themselves when run top-level, so the pool is the only way they run. It takes one
// -parallel slot for the whole set: the subtests do not call t.Parallel, and the pool runs them two at a time. The
// heavy set therefore leaves the serial phase and overlaps the light tests, instead of holding the package back for
// its ~558 s one-core pass. Without the race detector the heavy tests call t.Parallel on their own, and this test does
// nothing.
func TestServerTestsUnderRace(t *testing.T) {
	if !raceEnabled {
		t.Skip("the race detector is off: the heavy tests run in parallel on their own")
	}
	t.Parallel()
	tests := make(chan heavyServerTest)
	var running sync.WaitGroup
	for range 2 {
		running.Add(1)
		go func() {
			defer running.Done()
			for tt := range tests {
				t.Run(tt.name, tt.fn)
			}
		}()
	}
	for _, tt := range heavyServerTests {
		tests <- tt
	}
	close(tests)
	running.Wait()
}

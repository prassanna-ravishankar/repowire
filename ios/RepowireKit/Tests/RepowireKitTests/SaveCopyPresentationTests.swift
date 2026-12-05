import Testing

@testable import RepowireKit

struct SaveCopyPresentationTests {
    private func check(_ observed: Bool) { #expect(observed) }

    @Test func absenceBeforeAttachmentNeverReleases() {
        var state = SaveCopyPresentation()
        check(!state.reportIfGone(hasPresenter: false, hasWindow: false))
        state.requestDismissal()
        check(!state.beginDismissal())
        check(!state.reportIfGone(hasPresenter: false, hasWindow: false))
    }

    @Test func withdrawalDuringPresentationWaitsForAttachmentThenActualTeardown() {
        var state = SaveCopyPresentation()
        check(state.requestDismissal())
        check(!state.requestDismissal())
        check(!state.beginDismissal())
        state.observeAttachment()
        check(state.beginDismissal())
        check(!state.beginDismissal())
        check(!state.reportIfGone(hasPresenter: true, hasWindow: true))
        check(!state.reportIfGone(hasPresenter: false, hasWindow: true))
        check(!state.reportIfGone(hasPresenter: true, hasWindow: false))
        check(state.reportIfGone(hasPresenter: false, hasWindow: false))
        check(!state.reportIfGone(hasPresenter: false, hasWindow: false))
    }

    @Test(arguments: [true, false])
    func actualDismissalMayPrecedeExplicitDismissCompletion(_ completionFirst: Bool) {
        var state = SaveCopyPresentation()
        state.observeAttachment()
        check(!state.reportIfGone(hasPresenter: false, hasWindow: false))
        state.requestDismissal()
        if completionFirst { check(state.beginDismissal()) }
        check(state.reportIfGone(hasPresenter: false, hasWindow: false))
        check(!state.beginDismissal())
        check(!state.reportIfGone(hasPresenter: false, hasWindow: false))
    }
}

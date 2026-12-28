// The mobile keyboard can move the form between a field tap and its click.
// Only dismiss for a gesture that actually started and ended on the backdrop.
for (const dialog of document.querySelectorAll('[data-transaction-dialog]')) {
    let backdropPointer = null;
    let endedOnBackdrop = false;
    function reset() {
        backdropPointer = null;
        endedOnBackdrop = false;
    }
    dialog.addEventListener('pointerdown', event => {
        reset();
        if (event.isPrimary && event.button === 0 && event.target === dialog) {
            backdropPointer = event.pointerId;
        }
    });
    dialog.addEventListener('pointerup', event => {
        // Touch can capture the pointer, so hit-test the release coordinates.
        endedOnBackdrop = backdropPointer === event.pointerId &&
            document.elementFromPoint(event.clientX, event.clientY) === dialog;
    });
    dialog.addEventListener('pointercancel', reset);
    dialog.addEventListener('click', event => {
        const dismiss = event.target === dialog && event.detail > 0 && endedOnBackdrop;
        reset();
        if (dismiss) dialog.classList.add('hidden');
    });
}

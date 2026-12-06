// PDF.js follows Mozilla's document/page rendering API.
async function receiptImageDataURL(source) {
    const image = new Image();
    image.src = source;
    await image.decode();
    const canvas = document.createElement('canvas');
    canvas.width = image.naturalWidth;
    canvas.height = image.naturalHeight;
    canvas.getContext('2d').drawImage(image, 0, 0);
    return canvas.toDataURL('image/png');
}

function validateReceiptFile(file) {
    if (file.size > 10 * 1024 * 1024) throw new Error('Choose a receipt no larger than 10 MiB.');
    if (!file.type.startsWith('image/') && file.type !== 'application/pdf' && !/\.pdf$/i.test(file.name)) {
        throw new Error('Choose an image or PDF receipt.');
    }
}

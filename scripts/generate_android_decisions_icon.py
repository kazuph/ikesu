#!/usr/bin/env python3
"""Generate the Android icons.

The launcher icon is Ikesu.app's icon (apps/mac-client/Resources/AppIcon.icns).
The notification icon stays the koi silhouette from the approved Mac dialog bitmap,
drawn without smoothing.
"""
from pathlib import Path
import subprocess
import tempfile

ROOT = Path(__file__).resolve().parent.parent
SOURCE = ROOT / 'docs/brand/mac-dialog-icon.png'
APP_ICON = ROOT / 'apps/mac-client/Resources/AppIcon.icns'
RES = ROOT / 'apps/android/app/src/main/res'
DENSITIES = {'mdpi': 1, 'hdpi': 1.5, 'xhdpi': 2, 'xxhdpi': 3, 'xxxhdpi': 4}


def magick(*args):
    subprocess.run(['magick', *map(str, args)], check=True)


def main():
    with tempfile.TemporaryDirectory(prefix='ikesu-android-icon-') as temp:
        temp = Path(temp)
        silhouette = temp / 'silhouette.png'
        # Remove the paper and dotted background, retaining the fish's source pixels.
        magick(SOURCE, '-alpha', 'on', '-fill', 'none', '-opaque', '#F4F0E6',
               '-opaque', '#DDE4D3', '-channel', 'RGBA', '-fill', 'white',
               '-colorize', '100', '+channel', silhouette)
        subprocess.run(['iconutil', '-c', 'iconset', APP_ICON, '-o', temp / 'AppIcon.iconset'], check=True)
        app = temp / 'AppIcon.iconset' / 'icon_512x512@2x.png'
        for density, scale in DENSITIES.items():
            mipmap = RES / f'mipmap-{density}'
            drawable = RES / f'drawable-{density}'
            mipmap.mkdir(parents=True, exist_ok=True)
            drawable.mkdir(parents=True, exist_ok=True)
            # The whole Mac icon, frame included, where a launcher shows the plain bitmap.
            pixels = int(48 * scale)
            magick(app, '-filter', 'Lanczos', '-resize', f'{pixels}x{pixels}!',
                   '-strip', mipmap / 'ic_launcher.png')
            # The adaptive icon's layer is 108 dp and a launcher shows at most the middle 72 dp
            # through its mask, round on many phones. At 72 dp the Mac icon's rounded frame just
            # stays inside a 72 dp circle, on the black background of ic_launcher.xml.
            inner, outer = int(72 * scale), int(108 * scale)
            magick(app, '-filter', 'Lanczos', '-resize', f'{inner}x{inner}!',
                   '-background', 'none', '-gravity', 'center',
                   '-extent', f'{outer}x{outer}', '-strip', mipmap / 'ic_launcher_foreground.png')
            pixels = int(24 * scale)
            magick(silhouette, '-filter', 'point', '-resize', f'{pixels}x{pixels}!',
                   '-strip', drawable / 'ic_notification.png')


if __name__ == '__main__':
    main()

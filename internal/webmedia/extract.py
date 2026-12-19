import json
import re
import resource
import sys
from urllib.parse import urlsplit

from yt_dlp import YoutubeDL
from yt_dlp.networking import Request
from yt_dlp.utils import DownloadError, ExtractorError
from yt_dlp.networking.exceptions import RequestError


request = json.load(sys.stdin)
gateway = urlsplit(request['Proxy'])


def restrict(event, args):
    # 提取器及分片下载必须经过 Go 的地址审查，禁止回退到外部联网下载器。
    if event == 'socket.connect' and args[1] != (gateway.hostname, gateway.port):
        raise PermissionError('proxy required')
    if event in ('subprocess.Popen', 'os.system', 'os.posix_spawn'):
        raise PermissionError('native downloader required')


sys.addaudithook(restrict)
if request['Preview']:
    resource.setrlimit(resource.RLIMIT_FSIZE, (32 << 20, 32 << 20))
options = {
    'proxy': request['Proxy'], 'quiet': True, 'no_warnings': True,
    'cachedir': False, 'socket_timeout': 12, 'playlistend': request['Limit'],
    'http_headers': {'User-Agent': request['Agent']},
    'skip_unavailable_fragments': False, 'retries': 1, 'fragment_retries': 1,
    'external_downloader': {'default': 'native'}, 'fixup': 'never',
    'ffmpeg_location': '/nonexistent', 'js_runtimes': {}, 'noprogress': True,
    'ignoreerrors': not request['Save'], 'enable_file_urls': False,
}
if request['Referer']:
    options['http_headers']['Referer'] = request['Referer']


def valid(fmt):
    return (fmt.get('protocol') in ('https', 'http', 'm3u8_native', 'http_dash_segments')
            and not fmt.get('has_drm') and fmt.get('url', '').startswith(('http://', 'https://')))


def vod(track):
    if track.get('protocol') != 'm3u8_native':
        return True
    # 主清单本身没有 ENDLIST，在实际画质的子清单上判断点播及保护类型。
    try:
        with downloader.urlopen(Request(track['url'], headers=track.get('http_headers'))) as response:
            playlist = response.read(4 << 20).decode('utf-8', 'replace')
            track['url'] = response.url
    except (RequestError, DownloadError, ExtractorError, OSError):
        return False
    if '#EXT-X-ENDLIST' not in playlist or '#EXTINF:' not in playlist:
        return False
    if re.search(r'#EXT-X-KEY:METHOD=(?!NONE|AES-128)', playlist):
        return False
    track['hls_media_playlist_data'] = playlist
    return True


def entries(info):
    if not info or info.get('is_live') or info.get('live_status') in ('is_live', 'is_upcoming'):
        return
    if 'entries' in info:
        for child in info['entries']:
            yield from entries(child)
        return
    formats = [fmt for fmt in info.get('formats', [info]) if valid(fmt)]
    audio = [fmt for fmt in formats if fmt.get('vcodec') == 'none']
    videos = [fmt for fmt in formats if fmt.get('vcodec') != 'none']
    choices = {}
    for fmt in videos or audio:
        tracks = [fmt]
        if fmt.get('acodec') == 'none' and audio:
            tracks.append(audio[-1])
        choices[int(fmt.get('height') or 0)] = tracks
    if choices:
        yield info, choices, bool(videos)


with YoutubeDL(options) as downloader:
    for link, cookies in (request.get('Cookies') or {}).items():
        downloader._load_cookies(cookies, autoscope=link)
    info = downloader.extract_info(request['URL'], download=False)
    results = []
    for item, choices, video in entries(info):
        identity = str(item.get('id', ''))
        if request['Save']:
            if identity != request['ID'] or request['Height'] not in choices:
                continue
            for index, track in enumerate(choices[request['Height']]):
                if index and request['Preview']:
                    break
                if not vod(track):
                    raise ValueError('not on demand')
                if request['Preview'] and track.get('protocol') == 'm3u8_native':
                    downloader.params['test'] = True
                if request['Preview'] and track.get('fragments'):
                    track = dict(track, fragments=track['fragments'][:3])
                data = dict(item, **track)
                data.pop('requested_formats', None)
                data.pop('requested_downloads', None)
                ok, _ = downloader.dl('track' + str(index), data)
                if not ok:
                    raise ValueError('download failed')
            sys.exit(0)
        choices = {height: tracks for height, tracks in choices.items() if all(vod(track) for track in tracks)}
        if not choices:
            continue
        links = list(dict.fromkeys(fmt['url'] for tracks in choices.values() for fmt in tracks))
        best = choices[max(choices)][0]
        results.append(dict(ID=identity, Name=item.get('title'), Heights=sorted(choices, reverse=True),
                            Manifest=best.get('manifest_url'), Links=links, Video=video,
                            Duration=int(item.get('duration') or 0), Thumb=item.get('thumbnail'),
                            Ext=best.get('ext'), Codec=best.get('vcodec')))
        if len(results) >= request['Limit']:
            break
    if request['Save']:
        raise ValueError('media changed')
    print(json.dumps(results))

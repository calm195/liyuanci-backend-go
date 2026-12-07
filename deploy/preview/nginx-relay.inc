# Include at server level in the formal virtual host.
location = /_liyuanci_preview_media {
    internal;
    if ($request_method != POST) { return 204; }
    access_log off;
    error_log /dev/null crit;
    proxy_connect_timeout 200ms;
    proxy_send_timeout 500ms;
    proxy_read_timeout 500ms;
    proxy_next_upstream off;
    proxy_pass http://127.0.0.1:18082$request_uri;
}

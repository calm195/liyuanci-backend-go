limit_req zone=liyuanci_preview_api burst=20 nodelay;
limit_req_status 429;
limit_conn liyuanci_preview_uploads 2;
limit_conn_status 429;
include /etc/liyuanci-preview/nginx-proxy.inc;

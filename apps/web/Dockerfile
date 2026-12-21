FROM nginxinc/nginx-unprivileged:1.30.6-alpine
COPY apps/web/nginx.conf.template /etc/nginx/templates/default.conf.template
COPY dist/apps/web/browser /usr/share/nginx/html

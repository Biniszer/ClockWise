FROM nginxinc/nginx-unprivileged:1.30.6-alpine
USER root
RUN apk del --no-cache nginx-module-geoip nginx-module-image-filter nginx-module-njs nginx-module-xslt \
    && apk add --no-cache -X "https://nginx.org/packages/alpine/v$(cut -d. -f1,2 /etc/alpine-release)/main" nginx=1.30.9-r1 \
    && apk upgrade --no-cache
USER 101
COPY apps/web/nginx.conf.template /etc/nginx/templates/default.conf.template
COPY apps/web/security-headers.inc.template /etc/nginx/templates/security-headers.inc.template
COPY dist/apps/web/browser /usr/share/nginx/html

FROM node:22-slim AS build

WORKDIR /web

COPY web/package.json web/package-lock.json* ./
RUN npm ci

COPY web/ ./
ENV NEXT_TELEMETRY_DISABLED=1
RUN npm run build

FROM nginx:alpine

COPY --from=build /web/out/ /usr/share/nginx/html/
# A template: the entrypoint fills in ${NGINX_LOCAL_RESOLVERS} (the relay
# block's resolver) and writes /etc/nginx/conf.d/default.conf.
ENV NGINX_ENTRYPOINT_LOCAL_RESOLVERS=1
COPY web-image/nginx.conf /etc/nginx/templates/default.conf.template
COPY web-image/security-headers.conf /etc/nginx/conf.d/security-headers.conf

HEALTHCHECK --interval=30s --timeout=3s --start-period=5s --retries=3 \
  CMD wget -qO- http://localhost/health || exit 1

EXPOSE 80

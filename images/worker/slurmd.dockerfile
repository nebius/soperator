# syntax=docker.io/docker/dockerfile-upstream:1.20.0

ARG SLURM_BASE_IMAGE
ARG NEUBUNTU_BASE_IMAGE

FROM cr.eu-north1.nebius.cloud/soperator-proxy-docker-io/library/golang:1.27.3 AS docker_proxy_builder

WORKDIR /build

COPY go.mod go.sum ./
RUN go mod download

COPY cmd/soperator-docker-proxy cmd/soperator-docker-proxy
RUN --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=linux \
    go build -trimpath -ldflags='-s -w' -o soperator-docker-proxy ./cmd/soperator-docker-proxy

FROM ${NEUBUNTU_BASE_IMAGE} AS worker_pam_builder

RUN apt-get update && \
    apt-get install -y --no-install-recommends \
        gcc \
        libpam0g-dev && \
    apt-get clean && \
    rm -rf /var/lib/apt/lists/*

COPY images/common/pam_soperator_jail.c /usr/src/pam-soperator-jail/
COPY images/common/scripts/build_pam_soperator_jail.sh /usr/src/pam-soperator-jail/
RUN /bin/bash /usr/src/pam-soperator-jail/build_pam_soperator_jail.sh \
    /usr/src/pam-soperator-jail/pam_soperator_jail.c \
    /out

FROM ${SLURM_BASE_IMAGE} AS worker_slurmd

ARG SLURM_VERSION

# Install useful packages
RUN apt-get update && \
    apt -y install \
        pciutils \
        iproute2 \
        kmod \
        libncurses5-dev \
        supervisor \
        openssh-server && \
    apt-get clean && \
    rm -rf /var/lib/apt/lists/*

# Create dummy library for replacing GPU-specific libraries on CPU workers in GPU clusters
RUN ALT_ARCH="$(uname -m)" && \
    mkdir -p /usr/src/dummy && \
    cd /usr/src/dummy && \
    echo 'int main() { return 0; }' > dummy.c && \
    gcc -shared -o libdummy.so dummy.c && \
    mkdir -p "/lib/${ALT_ARCH}-linux-gnu" && \
    cp libdummy.so "/lib/${ALT_ARCH}-linux-gnu/"

COPY ansible/sssd.yml /opt/ansible/sssd.yml
COPY ansible/roles/sssd /opt/ansible/roles/sssd
RUN cd /opt/ansible && \
    ansible-playbook -i inventory/ -c local sssd.yml

# Install slurm сhroot plugin
COPY images/common/chroot-plugin/chroot.c /usr/src/chroot-plugin/
COPY images/common/scripts/install_chroot_plugin.sh /opt/bin/
RUN chmod +x /opt/bin/install_chroot_plugin.sh && \
    /opt/bin/install_chroot_plugin.sh && \
    rm /opt/bin/install_chroot_plugin.sh

# Install NCCL Debug SPANK plugin
COPY images/common/spank-nccl-debug/src /usr/src/soperator/spank/nccld-debug
COPY images/common/scripts/install_nccld_debug_plugin.sh /opt/bin/
RUN chmod +x /opt/bin/install_nccld_debug_plugin.sh && \
    /opt/bin/install_nccld_debug_plugin.sh && \
    rm /opt/bin/install_nccld_debug_plugin.sh

# Install NCCL Inspector PreConf SPANK plugin
COPY ansible/spank_nccl_inspector_preconf.yml /opt/ansible/spank_nccl_inspector_preconf.yml
COPY ansible/roles/spank_nccl_inspector_preconf /opt/ansible/roles/spank_nccl_inspector_preconf
RUN cd /opt/ansible && \
    ansible-playbook -i inventory/ -c local \
      -e "slurm_version=${SLURM_VERSION}" \
      -e spank_nccl_inspector_preconf_dump_dir_create=false \
      spank_nccl_inspector_preconf.yml

# Install enroot
COPY images/common/scripts/install_enroot.sh images/common/scripts/enroot_98-nvidia_ngx.patch /opt/bin/
RUN chmod +x /opt/bin/install_enroot.sh && \
    /opt/bin/install_enroot.sh && \
    rm /opt/bin/install_enroot.sh /opt/bin/enroot_98-nvidia_ngx.patch

# Copy enroot configuration
COPY images/common/enroot/enroot.conf /etc/enroot/
COPY images/common/enroot/custom-dirs.conf /etc/enroot/enroot.conf.d/
COPY --chmod=0755 images/common/enroot/30-nccl-debug.sh /etc/enroot/hooks.d/30-nccl-debug.sh
RUN chown 0:0 /etc/enroot/enroot.conf && \
    chmod 644 /etc/enroot/enroot.conf && \
    chown 0:0 /etc/enroot/enroot.conf.d/custom-dirs.conf && \
    chmod 644 /etc/enroot/enroot.conf.d/custom-dirs.conf

# Install slurm pyxis plugin
ARG SLURM_DEB_VERSION
ARG PYXIS_VERSION
COPY ansible/pyxis.yml /opt/ansible/pyxis.yml
COPY ansible/roles/pyxis /opt/ansible/roles/pyxis
RUN cd /opt/ansible && \
    ansible-playbook -i inventory/ -c local \
      -e "slurm_apt_version=${SLURM_DEB_VERSION}" \
      -e "pyxis_version=${PYXIS_VERSION}" \
      pyxis.yml && \
    apt-get clean && \
    rm -rf /var/lib/apt/lists/*

## Install nvidia-container-toolkit (for enroot usage)
COPY ansible/nvidia_container_toolkit.yml /opt/ansible/nvidia_container_toolkit.yml
COPY ansible/roles/nvidia_container_toolkit /opt/ansible/roles/nvidia_container_toolkit
RUN cd /opt/ansible && \
    ansible-playbook -i inventory/ -c local nvidia_container_toolkit.yml -t nvidia_container_toolkit

# Install Docker
COPY ansible/docker_engine.yml /opt/ansible/docker_engine.yml
COPY ansible/roles/docker_engine /opt/ansible/roles/docker_engine
RUN cd /opt/ansible && \
    ansible-playbook -i inventory/ -c local docker_engine.yml && \
    apt-get clean

# Copy Docker daemon config
COPY images/worker/docker/daemon.json /etc/docker/daemon.json

# Copy script for complementing jail filesystem in runtime
COPY images/common/scripts/complement_jail.py /opt/bin/slurm/

# Copy script for bind-mounting slurm into the jail
COPY images/common/scripts/bind_slurm_common.sh /opt/bin/slurm/

# Copy scontrol wrapper that is bind-mounted over /usr/bin/scontrol in the jail
COPY images/common/scripts/scontrol_wrapper.sh /opt/bin/slurm/

# Copy script for preparing an SSHD configuration compatible with the PAM jail
COPY images/common/scripts/prepare_sshd_pam_jail_config.sh /opt/bin/slurm/

# Copy scripts for rebooting K8s nodes and handing off worker operations
COPY images/common/scripts/reboot.sh /opt/bin/slurm/
COPY images/common/scripts/worker_handoff.py /opt/bin/slurm/

RUN chmod +x /opt/bin/slurm/complement_jail.py && \
    chmod +x /opt/bin/slurm/bind_slurm_common.sh && \
    chmod +x /opt/bin/slurm/scontrol_wrapper.sh && \
    chmod +x /opt/bin/slurm/prepare_sshd_pam_jail_config.sh && \
    chmod +x /opt/bin/slurm/reboot.sh && \
    chmod +x /opt/bin/slurm/worker_handoff.py

# Create single folder with slurm plugins for all architectures
RUN mkdir -p /usr/lib/slurm && \
    for dir in /usr/lib/*-linux-gnu/slurm; do \
      [ -d "$dir" ] && ln -sf $dir/* /usr/lib/slurm/ 2>/dev/null || true; \
    done

# Update linker cache
RUN ldconfig

# Delete users & home because they will be linked from jail
RUN rm /etc/passwd* /etc/group* /etc/shadow* /etc/gshadow*
RUN rm -rf /home

# Delete SSH "message of the day" scripts because they aren't needed on worker nodes
RUN rm -rf /etc/update-motd.d

# Apply the mounted worker limits after distribution defaults such as 10-coredump-debian.conf.
RUN ln -s /etc/security/limits.conf /etc/security/limits.d/99-soperator-worker.conf

# Install the native PAM module that places each SSH session in its own mount
# namespace and pivots it into /mnt/jail. Worker SSH sessions intentionally do
# not use the login node's per-user cgroup hook.
# Keep pam_soperator_jail last: it pivots the per-session sshd process into the
# jail, so any PAM session modules after it would also run inside the jail.
COPY --from=worker_pam_builder /out/ /
RUN sed -Ei \
      's/^[[:space:]]*@include[[:space:]]+common-account[[:space:]]*$/account substack common-account/' \
      /etc/pam.d/sshd && \
    grep -Eq '^[[:space:]]*account[[:space:]]+substack[[:space:]]+common-account[[:space:]]*$' \
      /etc/pam.d/sshd && \
    mkdir -p /etc/soperator/pam-slurm-adopt && \
    touch \
      /etc/soperator/pam-slurm-adopt/soperator-pam-slurm-adopt \
      /etc/soperator/pam-slurm-adopt/soperator-pam-slurm-adopt-users \
      /etc/soperator/pam-slurm-adopt/soperator-pam-slurm-adopt-groups && \
    chmod 0644 /etc/soperator/pam-slurm-adopt/* && \
    ln -s /etc/soperator/pam-slurm-adopt/soperator-pam-slurm-adopt \
      /etc/pam.d/soperator-pam-slurm-adopt && \
    echo "@include soperator-pam-slurm-adopt" >> /etc/pam.d/sshd && \
    echo "session required pam_soperator_jail.so /mnt/jail" >> /etc/pam.d/sshd

# Expose the port used for accessing slurmd
EXPOSE 6818

# Create dir and file for multilog hack
RUN mkdir -p /var/log/slurm/multilog && \
    touch /var/log/slurm/multilog/current && \
    ln -s /var/log/slurm/multilog/current /var/log/slurm/slurmd.log

# Copy slurmd entrypoint script
COPY images/worker/slurmd_entrypoint.sh /opt/bin/slurm/
COPY images/worker/write_soperator_metadata.sh /opt/bin/slurm/

# Copy worker init script (controller readiness + topology for ephemeral nodes)
COPY images/worker/worker_init.py /opt/bin/slurm/

# Copy supervisord entrypoint script
COPY images/worker/supervisord_entrypoint.sh /opt/bin/slurm/
COPY images/worker/supervisord.conf /etc/supervisor/conf.d/supervisord.conf
COPY images/common/scripts/docker_proxy_entrypoint.sh /opt/bin/slurm/
COPY images/worker/dockerd_entrypoint.sh /opt/bin/slurm/
COPY --from=docker_proxy_builder /build/soperator-docker-proxy /usr/bin/soperator-docker-proxy

RUN chmod +x /opt/bin/slurm/slurmd_entrypoint.sh && \
    chmod +x /opt/bin/slurm/write_soperator_metadata.sh && \
    chmod +x /opt/bin/slurm/supervisord_entrypoint.sh && \
    chmod +x /opt/bin/slurm/worker_init.py && \
    chmod +x /opt/bin/slurm/docker_proxy_entrypoint.sh && \
    chmod +x /opt/bin/slurm/dockerd_entrypoint.sh && \
    chmod +x /usr/bin/soperator-docker-proxy

# Start supervisord that manages both slurmd and sshd as child processes
ENTRYPOINT ["/opt/bin/slurm/supervisord_entrypoint.sh"]

# syntax=docker.io/docker/dockerfile-upstream:1.20.0

# https://github.com/nebius/ml-containers/tree/refs/heads/fix_nccl_test_checksum
FROM cr.nebius.cloud/ml-containers/ansible_roles:noble-20261201091619 AS sansible

# Install common packages
RUN apt update && \
    apt install -y openssh-client && \
    apt-get clean && \
    rm -rf /var/lib/apt/lists/*

# Copy all Ansible playbooks
COPY ansible/ /opt/ansible/
WORKDIR /opt/ansible/

# Copy the entrypoint script
COPY images/sansible/sansible_entrypoint.sh /opt/bin/
RUN chmod +x /opt/bin/sansible_entrypoint.sh

ARG SLURM_VERSION
ENV SLURM_VERSION=$SLURM_VERSION
ARG SLURM_DEB_VERSION
ENV SLURM_DEB_VERSION=$SLURM_DEB_VERSION

ENTRYPOINT ["/opt/bin/sansible_entrypoint.sh"]
